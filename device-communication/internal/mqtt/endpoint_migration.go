package mqtt

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/eclipse/paho.golang/paho"
)

const endpointCommand = "endpoint_migration_v1"

var endpointSN = regexp.MustCompile(`^[A-Z0-9]{16}$`)

type EndpointEnvelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

type EndpointReceipt struct {
	Command  string `json:"cmd"`
	Revision int32  `json:"revision"`
	Status   string `json:"status"`
}

func DecodeEndpointReceipt(sn string, raw []byte) (EndpointReceipt, bool) {
	var message struct {
		EndpointReceipt
		Data *EndpointReceipt `json:"data"`
	}
	if len(raw) == 0 || len(raw) > 1024 || !endpointSN.MatchString(sn) ||
		json.Unmarshal(raw, &message) != nil {
		return EndpointReceipt{}, false
	}
	receipt := message.EndpointReceipt
	if message.Data != nil {
		receipt = *message.Data
	}
	if receipt.Command != endpointCommand || receipt.Revision < 1 {
		return EndpointReceipt{}, false
	}
	switch receipt.Status {
	case "received", "applied", "failed", "rolled_back":
		return receipt, true
	default:
		return EndpointReceipt{}, false
	}
}

func (c *Client) PublishEndpointMigration(ctx context.Context, sn string, envelope EndpointEnvelope) error {
	if !endpointSN.MatchString(sn) || len(envelope.Payload) > 350 || len(envelope.Signature) != 128 {
		return errors.New("invalid endpoint envelope")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(envelope.Payload)
	if err != nil {
		return err
	}
	var target struct {
		Scope    string `json:"scope"`
		SN       string `json:"sn"`
		Revision int32  `json:"revision"`
	}
	if json.Unmarshal(payload, &target) != nil || target.Scope != "panel" || target.SN != sn || target.Revision < 1 {
		return errors.New("endpoint target mismatch")
	}
	if _, err := hex.DecodeString(envelope.Signature); err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		Command string `json:"cmd"`
		EndpointEnvelope
	}{endpointCommand, envelope})
	if err != nil {
		return err
	}
	if c == nil || c.cm == nil {
		return errors.New("MQTT unavailable")
	}
	_, err = c.cm.Publish(ctx, &paho.Publish{Topic: "cs_inv/" + sn + "/cmd", QoS: 1, Payload: body})
	return err
}
