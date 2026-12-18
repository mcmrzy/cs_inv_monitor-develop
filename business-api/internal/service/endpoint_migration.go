package service

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"inv-api-server/internal/model"
)

const EndpointMigrationCommand = "endpoint_migration_v1"

var endpointSN = regexp.MustCompile(`^[A-Z0-9]{16}$`)
var endpointLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func ValidEndpointSN(value string) bool { return endpointSN.MatchString(value) }

func validEndpointHost(host string, maxLength int) bool {
	if len(host) > maxLength || !strings.Contains(host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !endpointLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func ValidateEndpointMigration(input model.EndpointMigrationInput) error {
	switch input.Scope {
	case "app":
		if !input.PublishApp || input.AppPercent < 1 || input.AppPercent > 100 ||
			len(input.Targets) != 0 || input.MQTTHost != "" || input.MQTTPort != 0 {
			return errors.New("confirm App publication with a rollout of 1–100 percent")
		}
		u, err := url.Parse(input.APIBaseURL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "/api/v1" ||
			u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery ||
			!validEndpointHost(u.Hostname(), 253) || (u.Host != u.Hostname() && u.Port() == "") {
			return errors.New("invalid HTTPS API base URL")
		}
		if port := u.Port(); port != "" {
			if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
				return errors.New("invalid HTTPS port")
			}
		}
	case "panel":
		if input.APIBaseURL != "" || input.PublishApp || input.AppPercent != 0 || !validEndpointHost(input.MQTTHost, 63) ||
			input.MQTTPort < 1 || input.MQTTPort > 65535 || len(input.Targets) < 1 || len(input.Targets) > 100 {
			return errors.New("provide a TLS MQTT endpoint and 1–100 device SNs")
		}
		seen := make(map[string]bool, len(input.Targets))
		for _, sn := range input.Targets {
			if !ValidEndpointSN(sn) || seen[sn] {
				return errors.New("invalid or duplicate device SN")
			}
			seen[sn] = true
		}
	default:
		return errors.New("invalid endpoint scope")
	}
	return nil
}

// App cohorts are anonymous and stable across app restarts. The header is a
// rollout selector for public endpoint data, never an authentication factor.
func EndpointAppEligible(percent int, header string) bool {
	if percent == 100 {
		return true
	}
	bucket, err := strconv.Atoi(header)
	return err == nil && percent > 0 && percent < 100 && bucket >= 0 && bucket < percent*100
}

func EndpointMigrationKey(seedHex string) ed25519.PrivateKey {
	seed, err := hex.DecodeString(seedHex)
	if err != nil || len(seed) != ed25519.SeedSize || !strings.ContainsAny(seedHex, "123456789abcdefABCDEF") {
		return nil
	}
	return ed25519.NewKeyFromSeed(seed)
}

func SignEndpointMigration(key ed25519.PrivateKey, record model.EndpointMigration, sn string) (model.EndpointMigrationEnvelope, error) {
	if len(key) != ed25519.PrivateKeySize || record.Revision < 1 || record.PausedAt != nil {
		return model.EndpointMigrationEnvelope{}, errors.New("endpoint configuration unavailable")
	}
	var payload any
	switch record.Scope {
	case "app":
		payload = struct {
			Scope      string `json:"scope"`
			Revision   int32  `json:"revision"`
			APIBaseURL string `json:"api_base_url"`
		}{record.Scope, record.Revision, record.APIBaseURL}
	case "panel":
		if !ValidEndpointSN(sn) {
			return model.EndpointMigrationEnvelope{}, errors.New("invalid target")
		}
		payload = struct {
			Scope    string `json:"scope"`
			Revision int32  `json:"revision"`
			SN       string `json:"sn"`
			MQTTHost string `json:"mqtt_host"`
			MQTTPort int    `json:"mqtt_port"`
		}{record.Scope, record.Revision, sn, record.MQTTHost, record.MQTTPort}
	default:
		return model.EndpointMigrationEnvelope{}, errors.New("invalid scope")
	}
	wire, err := json.Marshal(payload)
	if err != nil {
		return model.EndpointMigrationEnvelope{}, err
	}
	signature := ed25519.Sign(key, append([]byte("CSERGY-ENDPOINTS-V1\n"), wire...))
	return model.EndpointMigrationEnvelope{
		Payload:   base64.RawURLEncoding.EncodeToString(wire),
		Signature: hex.EncodeToString(signature),
	}, nil
}
