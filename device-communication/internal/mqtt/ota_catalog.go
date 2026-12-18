package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/eclipse/paho.golang/paho"
	"strings"
)

func (c *Client) SetPanelQueryHandler(handler func(string, []byte) bool) { c.onPanelQuery = handler }

// Catalog queries use the existing device-up OTA topic, with a separate type.
// Consume them before normal OTA records and before any status side effect.
func (c *Client) dispatchPanelRPC(topic string, payload []byte, retained bool) bool {
	parts := strings.Split(topic, "/")
	if len(parts) != 4 || parts[0] != "cs_inv" || parts[2] != "ota" || parts[3] != "status" || len(payload) > 512 {
		return false
	}
	var envelope struct {
		Data struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	if json.Unmarshal(payload, &envelope) != nil || (envelope.Data.Type != "catalog.query" && envelope.Data.Type != "weather.query") {
		return false
	}
	if !retained && c.onPanelQuery != nil {
		c.onPanelQuery(parts[1], payload)
	}
	return true
}
func (c *Client) PublishPanelRPC(ctx context.Context, sn string, payload []byte) error {
	if c.cm == nil {
		return errors.New("MQTT is not connected")
	}
	if len(payload) > 1800 {
		return errors.New("firmware catalog reply exceeds device limit")
	}
	_, err := c.cm.Publish(ctx, &paho.Publish{Topic: "cs_inv/" + sn + "/ota/cmd", Payload: payload, QoS: 1, Retain: false})
	return err
}
