// Package otarelease implements the deployed CS_INV_OTA_V1 panel protocol.
// The unrelated V2 object format in pkg/otamanifest is not interchangeable.
package otarelease

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

const PublicKeyHex = "c600cb6b8909f23101306578bd3e27ce8955e18e14dc4849cea5da14e5c787fc"
const SignPath = "/v1/ota/sign"
const MaxPanelBytes = 0x1a0000

var (
	panelVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-modbus-(unified|full)$`)
	digest       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func PublicKey() ed25519.PublicKey {
	b, _ := hex.DecodeString(PublicKeyHex)
	return ed25519.PublicKey(b)
}

// Do not fall back to legacy unsigned publication on an unknown Modbus variant.
func Required(target, version string) bool {
	return (target == "esp" && strings.Contains(strings.ToLower(version), "-modbus-")) ||
		strings.Contains(strings.ToLower(version), "-cvte")
}

type Manifest struct {
	Target          string `json:"target"`
	Version         string `json:"version"`
	Size            int64  `json:"size"`
	SHA256          string `json:"sha256"`
	SecurityVersion uint32 `json:"security_version"`
}

func (m Manifest) Panel() bool {
	return m.Target == "esp" && len(m.Version) <= 31 && panelVersion.MatchString(m.Version) &&
		m.Size >= 384 && m.Size <= MaxPanelBytes && digest.MatchString(m.SHA256) && m.SecurityVersion > 0
}

func (m Manifest) Message() []byte {
	return []byte(fmt.Sprintf("CS_INV_OTA_V1\ntarget=%s\nversion=%s\nsize=%d\nsha256=%s\nsecurity_version=%d\n",
		m.Target, m.Version, m.Size, m.SHA256, m.SecurityVersion))
}

func (m Manifest) Verify(key ed25519.PublicKey, signature string) bool {
	if m.SecurityVersion == 0 || len(key) != ed25519.PublicKeySize || len(signature) != 88 {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(signature)
	return err == nil && len(raw) == ed25519.SignatureSize && ed25519.Verify(key, m.Message(), raw)
}

type Request struct {
	Manifest
	Filename string `json:"filename"`
}
type Response struct {
	Signature string `json:"release_signature"`
}
