//go:build !lite && !liteweb

package mqttclient

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/recording"
)

func TestStartWithActionsHandlers(t *testing.T) {
	update := func(string, string, []byte) error { return nil }
	for _, test := range []struct {
		name   string
		config config.MQTTConfig
		update func(string, string, []byte) error
	}{
		{name: "overlay handler", config: config.MQTTConfig{Broker: "tcp://127.0.0.1:1"}},
		{name: "recording handler", config: config.MQTTConfig{Broker: "tcp://127.0.0.1:1", RecordingTriggers: true}, update: update},
		{name: "scene handler", config: config.MQTTConfig{Broker: "tcp://127.0.0.1:1", SceneTriggers: true}, update: update},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := StartWithActions(t.Context(), test.config, test.update, nil, nil)
			if client != nil || err == nil {
				client.Close()
				t.Fatalf("missing handler accepted: %v", err)
			}
		})
	}
	client, err := StartWithActions(t.Context(), config.MQTTConfig{}, nil, nil, nil)
	if client != nil || err != nil {
		t.Fatalf("disabled MQTT started a client: %v", err)
	}
	client, err = StartWithActions(t.Context(), config.MQTTConfig{SceneTriggers: true}, update, nil, func(string, string, string, string, string, string, int) error { return nil })
	if client != nil || err == nil {
		client.Close()
		t.Fatal("enabled scene triggers without a broker were accepted")
	}
}

// Every publication is followed by an overlay barrier through the same bounded
// ordered consumer. An ignored command must reach the barrier without invoking
// the scene callback, including when a broker sends an unsubscribed topic.
func TestSceneTopics(t *testing.T) {
	type sceneEvent struct {
		source     string
		filter     string
		action     string
		id         string
		scene      string
		mode       string
		ttlSeconds int
	}
	validPayload := `{"id":"Alarm_1","scene":"warning.scene","mode":"insert","ttl_seconds":30}`
	validEvent := sceneEvent{source: "Cam_1", filter: "site.filter-1", action: "trigger", id: "Alarm_1", scene: "warning.scene", mode: "insert", ttlSeconds: 30}
	boundaryPayload := fmt.Sprintf(`{"id":%q,"scene":%q,"mode":"fault","ttl_seconds":3600}`, strings.Repeat("a", 128), strings.Repeat("b", 128))
	for _, enabled := range []bool{false, true} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close() })
			events := make(chan sceneEvent, 4)
			cfg := config.MQTTConfig{Broker: "tcp://" + listener.Addr().String(), TopicPrefix: "site/gate", ClientID: "scene-fixture", SceneTriggers: enabled, KeepAliveSeconds: 30}
			client, err := StartWithActions(t.Context(), cfg, func(id, filename string, data []byte) error {
				events <- sceneEvent{source: id, filter: filename, action: "overlay", id: string(data)}
				return nil
			}, nil, func(source, filter, action, id, scene, mode string, ttlSeconds int) error {
				events <- sceneEvent{source: source, filter: filter, action: action, id: id, scene: scene, mode: mode, ttlSeconds: ttlSeconds}
				if id == "callback-error" {
					return errors.New("fixture callback failure")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			var conn *net.TCPConn
			t.Cleanup(func() {
				client.Close()
				if conn != nil {
					conn.Close()
				}
			})
			if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, err = listener.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			receive := func() packets.ControlPacket {
				t.Helper()
				packet, err := packets.ReadPacket(conn)
				if err != nil {
					t.Fatal(err)
				}
				return packet
			}
			send := func(packet packets.ControlPacket) {
				t.Helper()
				if err := packet.Write(conn); err != nil {
					t.Fatal(err)
				}
			}
			if _, ok := receive().(*packets.ConnectPacket); !ok {
				t.Fatal("missing CONNECT")
			}
			send(packets.NewControlPacket(packets.Connack))
			sub, ok := receive().(*packets.SubscribePacket)
			if !ok || !slices.Contains(sub.Topics, "site/gate/+/+") || slices.Contains(sub.Topics, "site/gate/scene/+/+/+") != enabled {
				t.Fatalf("unexpected scene subscription: %#v", sub)
			}
			ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
			ack.MessageID = sub.MessageID
			ack.ReturnCodes = make([]byte, len(sub.Topics))
			send(ack)
			publish := func(topic, payload string, retained, duplicate bool) {
				t.Helper()
				packet := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
				packet.TopicName, packet.Payload = "site/gate/"+topic, []byte(payload)
				packet.Retain, packet.Dup = retained, duplicate
				send(packet)
			}
			for index, test := range []struct {
				name      string
				topic     string
				payload   string
				retained  bool
				duplicate bool
				want      *sceneEvent
			}{
				{name: "insert", payload: validPayload, want: &validEvent},
				{name: "set", payload: `{"id":"permanent","scene":"normal","mode":"set"}`, want: &sceneEvent{source: validEvent.source, filter: validEvent.filter, action: "trigger", id: "permanent", scene: "normal", mode: "set"}},
				{name: "overlay", payload: `{"id":"overlay","scene":"alarm","mode":"overlay","ttl_seconds":1}`, want: &sceneEvent{source: validEvent.source, filter: validEvent.filter, action: "trigger", id: "overlay", scene: "alarm", mode: "overlay", ttlSeconds: 1}},
				{name: "fault", payload: `{"id":"fault","scene":"offline","mode":"fault"}`, want: &sceneEvent{source: validEvent.source, filter: validEvent.filter, action: "trigger", id: "fault", scene: "offline", mode: "fault"}},
				{name: "cancel", topic: "scene/Cam_1/site.filter-1/cancel", payload: `{"id":"Alarm_1"}`, want: &sceneEvent{source: validEvent.source, filter: validEvent.filter, action: "cancel", id: "Alarm_1"}},
				{name: "renew", topic: "scene/Cam_1/site.filter-1/renew", payload: `{"id":"Alarm_1","ttl_seconds":3600}`, want: &sceneEvent{source: validEvent.source, filter: validEvent.filter, action: "renew", id: "Alarm_1", ttlSeconds: 3600}},
				{name: "payload boundary", payload: validPayload + strings.Repeat(" ", maxScenePayloadBytes-len(validPayload)), want: &validEvent},
				{name: "token boundaries", topic: "scene/" + strings.Repeat("s", 96) + "/" + strings.Repeat("f", 96) + "/trigger", payload: boundaryPayload, want: &sceneEvent{source: strings.Repeat("s", 96), filter: strings.Repeat("f", 96), action: "trigger", id: strings.Repeat("a", 128), scene: strings.Repeat("b", 128), mode: "fault", ttlSeconds: 3600}},
				{name: "retained", payload: validPayload, retained: true},
				{name: "duplicate", payload: validPayload, duplicate: true},
				{name: "malformed", payload: `{"id":`},
				{name: "unknown field", payload: `{"id":"one","scene":"alarm","mode":"fault","unexpected":true}`},
				{name: "unknown action", topic: "scene/Cam_1/site.filter-1/delete", payload: validPayload},
				{name: "multiple documents", payload: validPayload + `{}`},
				{name: "null", payload: `null`},
				{name: "array", payload: `[]`},
				{name: "missing ID", payload: `{"scene":"alarm","mode":"fault"}`},
				{name: "missing scene", payload: `{"id":"one","mode":"fault"}`},
				{name: "missing mode", payload: `{"id":"one","scene":"alarm"}`},
				{name: "unsupported mode", payload: `{"id":"one","scene":"alarm","mode":"unknown"}`},
				{name: "oversized payload", payload: validPayload + strings.Repeat(" ", maxScenePayloadBytes-len(validPayload)+1)},
				{name: "oversized source", topic: "scene/" + strings.Repeat("s", 97) + "/site.filter-1/trigger", payload: validPayload},
				{name: "oversized filter", topic: "scene/Cam_1/" + strings.Repeat("f", 97) + "/trigger", payload: validPayload},
				{name: "oversized ID", payload: fmt.Sprintf(`{"id":%q,"scene":"alarm","mode":"fault"}`, strings.Repeat("i", 129))},
				{name: "oversized scene", payload: fmt.Sprintf(`{"id":"one","scene":%q,"mode":"fault"}`, strings.Repeat("s", 129))},
				{name: "source token", topic: "scene/cam space/site.filter-1/trigger", payload: validPayload},
				{name: "filter token", topic: "scene/Cam_1/滤镜/trigger", payload: validPayload},
				{name: "empty source", topic: "scene//site.filter-1/trigger", payload: validPayload},
				{name: "relative source", topic: "scene/../site.filter-1/trigger", payload: validPayload},
				{name: "ID token", payload: `{"id":"a/b","scene":"alarm","mode":"fault"}`},
				{name: "scene token", payload: `{"id":"one","scene":"警告","mode":"fault"}`},
				{name: "relative ID", payload: `{"id":"..","scene":"alarm","mode":"fault"}`},
				{name: "negative TTL", payload: `{"id":"one","scene":"alarm","mode":"fault","ttl_seconds":-1}`},
				{name: "excessive TTL", payload: `{"id":"one","scene":"alarm","mode":"fault","ttl_seconds":3601}`},
				{name: "string TTL", payload: `{"id":"one","scene":"alarm","mode":"fault","ttl_seconds":"1"}`},
				{name: "fractional TTL", payload: `{"id":"one","scene":"alarm","mode":"fault","ttl_seconds":0.5}`},
				{name: "timed set", payload: `{"id":"one","scene":"alarm","mode":"set","ttl_seconds":1}`},
				{name: "untimed insert", payload: `{"id":"one","scene":"alarm","mode":"insert"}`},
				{name: "untimed overlay", payload: `{"id":"one","scene":"alarm","mode":"overlay"}`},
				{name: "cancel ID", topic: "scene/Cam_1/site.filter-1/cancel", payload: `{}`},
				{name: "cancel TTL", topic: "scene/Cam_1/site.filter-1/cancel", payload: `{"id":"one","ttl_seconds":1}`},
				{name: "cancel extra scene", topic: "scene/Cam_1/site.filter-1/cancel", payload: `{"id":"one","scene":"alarm"}`},
				{name: "renew ID", topic: "scene/Cam_1/site.filter-1/renew", payload: `{"ttl_seconds":10}`},
				{name: "renew TTL", topic: "scene/Cam_1/site.filter-1/renew", payload: `{"id":"one"}`},
				{name: "renew extra mode", topic: "scene/Cam_1/site.filter-1/renew", payload: `{"id":"one","mode":"fault","ttl_seconds":10}`},
				{name: "overlay size stays bounded", topic: "overlay/oversized.txt", payload: strings.Repeat("a", 1025)},
				{name: "callback error continues", payload: `{"id":"callback-error","scene":"alarm","mode":"fault"}`, want: &sceneEvent{source: validEvent.source, filter: validEvent.filter, action: "trigger", id: "callback-error", scene: "alarm", mode: "fault"}},
			} {
				topic := test.topic
				if topic == "" {
					topic = "scene/Cam_1/site.filter-1/trigger"
				}
				publish(topic, test.payload, test.retained, test.duplicate)
				marker := strconv.Itoa(index)
				publish("overlay/barrier.txt", marker, true, false)
				want := []sceneEvent{}
				if enabled && test.want != nil {
					want = append(want, *test.want)
				}
				want = append(want, sceneEvent{source: "overlay", filter: "barrier.txt", action: "overlay", id: marker})
				for _, expected := range want {
					select {
					case got := <-events:
						if got != expected {
							t.Fatalf("%s: got %#v, want %#v", test.name, got, expected)
						}
					case <-time.After(2 * time.Second):
						t.Fatalf("%s: missing %#v", test.name, expected)
					}
				}
			}
			client.Close()
			if _, ok := receive().(*packets.DisconnectPacket); !ok {
				t.Fatal("missing DISCONNECT")
			}
		})
	}
}

// Exercise the actual Paho router, SUBACK and ordered callbacks on loopback.
func TestRecordingTopics(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		dir := t.TempDir()
		input := media.NewFanout(4)
		recorder, err := recording.Start(t.Context(), input, recording.Config{
			Directory: dir, PreEventDuration: 5 * time.Second, EventPostDuration: 250 * time.Millisecond,
			RingBytes: 1 << 20, MaxBytes: 2 << 20, MaxFiles: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer recorder.Close()
		input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}})
		events := make(chan string, 12)
		cfg := config.MQTTConfig{Broker: "tcp://" + listener.Addr().String(), TopicPrefix: "site/gate", ClientID: "fixture", RecordingTriggers: enabled, KeepAliveSeconds: 30}
		client, err := StartWithRecording(t.Context(), cfg, func(id, file string, data []byte) error {
			events <- id + "/" + file + ":" + string(data)
			return nil
		}, func(source string) error {
			if err := recorder.Trigger(); err != nil {
				return err
			}
			events <- "record:" + source
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		conn, err := listener.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		receive := func() packets.ControlPacket {
			t.Helper()
			pkt, err := packets.ReadPacket(conn)
			if err != nil {
				t.Fatal(err)
			}
			return pkt
		}
		send := func(pkt packets.ControlPacket) {
			t.Helper()
			if err := pkt.Write(conn); err != nil {
				t.Fatal(err)
			}
		}
		if _, ok := receive().(*packets.ConnectPacket); !ok {
			t.Fatal("missing CONNECT")
		}
		send(packets.NewControlPacket(packets.Connack))
		sub := receive().(*packets.SubscribePacket)
		if !slices.Contains(sub.Topics, "site/gate/+/+") || slices.Contains(sub.Topics, "site/gate/recording/+/trigger") != enabled {
			t.Fatalf("unexpected MQTT topics: %v", sub.Topics)
		}
		ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
		ack.MessageID = sub.MessageID
		ack.ReturnCodes = make([]byte, len(sub.Topics))
		send(ack)
		publish := func(topic, value string, retained bool) {
			pkt := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
			pkt.TopicName, pkt.Payload, pkt.Retain = "site/gate/"+topic, []byte(value), retained
			send(pkt)
		}
		publish("overlay/sensor.json", `{"reading":10}`, true)
		publish("recording/cam/trigger", "1", true)
		publish("recording/cam/trigger", "on", false)
		publish("recording/cam/trigger", "1", false)
		publish("overlay/ignored.txt", strings.Repeat("a", 1025), false)
		publish("recording/ordinary.txt", "ok", false)
		want := []string{`overlay/sensor.json:{"reading":10}`}
		if enabled {
			want = append(want, "record:cam")
		}
		want = append(want, "recording/ordinary.txt:ok")
		for _, expected := range want {
			select {
			case got := <-events:
				if got != expected {
					t.Fatalf("trigger=%t, got %q, want %q", enabled, got, expected)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("trigger=%t missing %q", enabled, expected)
			}
		}
		client.Close()
		if _, ok := receive().(*packets.DisconnectPacket); !ok {
			t.Fatal("missing DISCONNECT")
		}
		if enabled {
			input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, PTS90k: 3600, DTS90k: 3600, NALUs: [][]byte{{0x41, 0x9a}}})
			deadline := time.Now().Add(2 * time.Second)
			for recorder.Stats().EventFiles < 1 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		}
		recorder.Close()
		files, err := filepath.Glob(filepath.Join(dir, "event-*.ps"))
		if err != nil || enabled && len(files) != 1 || !enabled && len(files) != 0 || recorder.Stats().ErrorCount > 0 {
			t.Fatalf("trigger=%t recorded %d files: %v", enabled, len(files), err)
		}
		if enabled {
			data, err := os.ReadFile(files[0])
			if err != nil || bytes.Count(data, []byte{0, 0, 1, 0xe0}) != 2 {
				t.Fatalf("missing event pre-roll or post-roll: %v", err)
			}
		}
	}
}
