package gb28181

import (
	"net"
	"testing"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestMediaIPsOnlyAuthorizeMediaForOneTarget(t *testing.T) {
	registrar := net.ParseIP("192.0.2.10")
	mediaIP := net.ParseIP("192.0.2.11")
	target := &targetState{serverIPs: []net.IP{registrar}, cfg: config.Platform{MediaIPs: []string{mediaIP.String()}}}
	if !target.acceptsMedia(registrar) || !target.acceptsMedia(mediaIP) || target.acceptsSource(mediaIP) {
		t.Fatal("media destinations must be independent of SIP source authentication")
	}
	if target.acceptsMedia(net.ParseIP("192.0.2.12")) || (&targetState{serverIPs: []net.IP{registrar}}).acceptsMedia(mediaIP) {
		t.Fatal("accepted a media destination outside this target's address set")
	}
}

func TestFindTargetUsesConfiguredPlatformAndDeviceIdentity(t *testing.T) {
	manager := &Manager{targets: nil}
	fanout := media.NewFanout(1)
	manager.AddTarget("source-a", config.Platform{ID: "target-a", Server: "192.0.2.10:5071", ServerID: "platform", Username: "device-a", DeviceID: "device-a", ChannelID: "channel-a"}, fanout)
	manager.AddTarget("source-b", config.Platform{ID: "target-b", Server: "192.0.2.10:5072", ServerID: "platform", Username: "device-b", DeviceID: "device-b", ChannelID: "channel-b"}, fanout)

	req := sip.NewRequest(sip.MESSAGE, sip.Uri{Scheme: "sip", User: "device-a", Host: "gateway", Port: 5060})
	req.SetSource("192.0.2.10:5071")
	if manager.findTarget(req, "channel-a") != nil {
		t.Fatal("accepted a request without a platform From identity")
	}
	req.AppendHeader(sip.NewHeader("From", "<sip:platform@domain>;tag=remote"))
	if target := manager.findTarget(req, "channel-a"); target == nil || target.cfg.ID != "target-a" {
		t.Fatalf("did not route channel-a to target-a: %+v", target)
	}
	if target := manager.findTarget(req, "platform-root"); target != nil {
		t.Fatalf("accepted unknown DeviceID for a configured platform: %+v", target)
	}
	if target := manager.findTarget(req, "channel-b"); target != nil {
		t.Fatalf("routed another target's channel across platform identity: %+v", target)
	}
	req.SetSource("192.0.2.11:5071")
	if manager.findTarget(req, "channel-a") != nil {
		t.Fatal("accepted a different platform IP with the right source port")
	}
}

func TestRoutingChecksPlatformAndAllLocalIdentitiesBeforePort(t *testing.T) {
	m := &Manager{}
	for _, suffix := range []string{"1", "2"} {
		m.AddTarget(suffix, config.Platform{
			ID: suffix, Server: "192.0.2.10:506" + suffix, ServerID: "platform",
			Username: "shared-auth", RegistrationID: "aor", DeviceID: "device" + suffix, ChannelID: "channel" + suffix,
		}, media.NewFanout(1))
	}
	for _, tc := range []struct{ addr, user, to, from, body, want string }{
		{"192.0.2.10:6000", "aor", "device1", "platform", "channel1", "1"},
		{"192.0.2.10:5062", "aor", "aor", "platform", "channel1", "1"},
		{"192.0.2.10:5062", "aor", "aor", "platform", "", "2"},
		{"192.0.2.10:6000", "aor", "aor", "platform", "", ""},
		{"192.0.2.10:5061", "aor", "channel2", "platform", "channel1", ""},
		{"192.0.2.10:5061", "shared-auth", "shared-auth", "platform", "device1", ""},
		{"192.0.2.10:5061", "unknown", "unknown", "device1", "channel1", ""},
		{"192.0.2.10:5061", "aor", "device1", "wrong", "channel1", ""},
		{"192.0.2.11:5061", "aor", "device1", "platform", "channel1", ""},
	} {
		req := sip.NewRequest(sip.MESSAGE, sip.Uri{Scheme: "sip", User: tc.user, Host: "gateway"})
		req.SetSource(tc.addr)
		req.AppendHeader(sip.NewHeader("To", "<sip:"+tc.to+"@domain>"))
		req.AppendHeader(sip.NewHeader("From", "<sip:"+tc.from+"@domain>;tag=remote"))
		got := m.findTarget(req, tc.body)
		var want *targetState
		for _, target := range m.targets {
			if target.cfg.ID == tc.want {
				want = target
			}
		}
		if got != want {
			t.Errorf("incorrect target for %+v", tc)
		}
	}
}
