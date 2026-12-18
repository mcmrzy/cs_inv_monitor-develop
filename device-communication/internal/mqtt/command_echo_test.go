package mqtt_test

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"inv-device-server/internal/config"
	"inv-device-server/internal/mqtt"
	"inv-device-server/internal/service"
	"inv-device-server/pkg/logger"

	"github.com/alicebob/miniredis/v2"
	"github.com/eclipse/paho.golang/packets"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Use the production MQTT callback and state manager. The local broker sends
// QoS 1 messages and waits for PUBACK so assertions run after message handling.
func commandEchoPublisher(t *testing.T, hub *mqtt.Hub) (*mqtt.Client, func(string, string)) {
	t.Helper()
	require.NoError(t, logger.Init(&config.LogConfig{Level: "error"}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan net.Conn, 1)
	acks := make(chan uint16, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
		for {
			packet, err := packets.ReadPacket(conn)
			if err != nil {
				return
			}
			var response *packets.ControlPacket
			switch packet.Type {
			case packets.CONNECT:
				response = packets.NewControlPacket(packets.CONNACK)
			case packets.SUBSCRIBE:
				response = packets.NewControlPacket(packets.SUBACK)
				ack := response.Content.(*packets.Suback)
				ack.PacketID = packet.PacketID()
				ack.Reasons = []byte{1}
			case packets.PUBACK:
				acks <- packet.PacketID()
				continue
			case packets.PINGREQ:
				response = packets.NewControlPacket(packets.PINGRESP)
			case packets.DISCONNECT:
				return
			default:
				continue
			}
			if _, err := response.WriteTo(conn); err != nil {
				return
			}
			if packet.Type == packets.SUBSCRIBE {
				ready <- conn
			}
		}
	}()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	client := mqtt.NewClient(&config.MQTTConfig{Broker: host, Port: port, ClientID: "command-echo-test"}, hub)
	require.NoError(t, client.Connect(ctx))
	t.Cleanup(client.Disconnect)
	var conn net.Conn
	select {
	case conn = <-ready:
	case <-done:
		t.Fatal("local MQTT broker stopped before subscribing")
	case <-time.After(3 * time.Second):
		t.Fatal("local MQTT subscription timed out")
	}
	var packetID uint16
	return client, func(topic, payload string) {
		t.Helper()
		packetID++
		publish := &packets.Publish{
			Topic: topic, Payload: []byte(payload), QoS: 1,
			PacketID: packetID, Properties: &packets.Properties{},
		}
		_, err := publish.WriteTo(conn)
		require.NoError(t, err)
		select {
		case id := <-acks:
			require.Equal(t, packetID, id)
		case <-done:
			t.Fatal("local MQTT broker stopped before PUBACK")
		case <-time.After(3 * time.Second):
			t.Fatal("MQTT message was not processed")
		}
	}
}

func TestCommandEchoDoesNotKeepDeviceOnline(t *testing.T) {
	for _, topic := range []string{"cs_inv/SN/cmd", "cs_inv/SN/ota/cmd"} {
		t.Run(topic, func(t *testing.T) {
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = rdb.Close() })
			hub := mqtt.NewHub(rdb)
			state := service.NewDeviceStateManager(rdb, "", "")
			hub.SetStateManager(state)
			client, publish := commandEchoPublisher(t, hub)
			require.NoError(t, state.UpdateHeartbeat(t.Context(), "SN"))
			mr.FastForward(4*time.Minute + 50*time.Second)

			publish(topic, `{"action":"start","task_id":"123"}`)
			require.Equal(t, 10*time.Second, mr.TTL("device:heartbeat:SN"), "a command echo must not refresh the device heartbeat")
			require.Zero(t, hub.GetStats().DataReceived, "downlink commands are not received device data")
			mr.FastForward(11 * time.Second)
			require.False(t, hub.IsDeviceOnline("SN"), "an unresponsive device must become offline even while commands are retried")

			publish(topic, `{"action":"start","task_id":"123"}`)
			require.False(t, hub.IsDeviceOnline("SN"), "a command echo must not bring an offline device online")

			// Genuine device data and OTA reports must still refresh liveness
			// and reach their registered handlers.
			publish("cs_inv/SN/data/ac", `{"voltage":230}`)
			require.True(t, hub.IsDeviceOnline("SN"))
			require.Equal(t, 5*time.Minute, mr.TTL("device:heartbeat:SN"))
			var statusSN, statusPayload string
			client.SetOtaStatusHandler(func(sn string, payload []byte) {
				statusSN, statusPayload = sn, string(payload)
			})
			publish("cs_inv/SN/ota/status", `{"state":"accepted","task_id":"123"}`)
			require.Equal(t, "SN", statusSN)
			require.Equal(t, `{"state":"accepted","task_id":"123"}`, statusPayload)
		})
	}
}
