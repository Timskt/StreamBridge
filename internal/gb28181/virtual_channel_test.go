package gb28181

import (
	"encoding/xml"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestSharedVirtualCatalogAndPlaybackOnWire(t *testing.T) {
	original, detail, wide := media.NewFanout(8), media.NewFanout(8), media.NewFanout(8)
	target := config.Platform{ID: "platform", ServerID: "server", Domain: "domain", DeviceID: "device", ChannelID: "channel", RegistrationID: "aor", Username: "auth", Password: "fixture", RegisterExpires: 60, KeepaliveSeconds: 60, VirtualChannels: []string{"detail", "wide"}}
	channels := map[string]Channel{
		"detail": {ID: "detail-id", Name: "Detail & crop", Fanout: detail},
		"wide":   {ID: "wide-id", Name: "Wide", Fanout: wide},
	}
	p := startPlatformWithChannels(t, 2*time.Second, original, target, channels)
	p.register(t)
	snapshot := p.manager.Snapshot()
	if len(snapshot.Sources) != 1 || len(snapshot.Sources[0].Targets) != 1 || len(snapshot.Sources[0].Targets[0].VirtualChannels) != 2 || snapshot.Sources[0].Targets[0].VirtualChannels[0] != "detail" {
		t.Fatalf("shared registration status omitted its catalog channels: %+v", snapshot.Sources)
	}
	sendMessage := func(body string, seq uint32) []byte {
		t.Helper()
		req := p.request(sip.MESSAGE, "message", "", sip.GenerateBranch(), seq)
		req.SetBody([]byte(body))
		p.send(t, req)
		var result []byte
		for range 2 {
			switch msg := p.read(t).(type) {
			case *sip.Response:
				if msg.StatusCode != 200 {
					t.Fatalf("MESSAGE status %d", msg.StatusCode)
				}
			case *sip.Request:
				if msg.Method != sip.MESSAGE {
					t.Fatalf("expected only one registration, got %s", msg.Method)
				}
				result = msg.Body()
				p.send(t, sip.NewResponseFromRequest(msg, 200, "OK", nil))
			}
		}
		return result
	}
	catalog := sendMessage("<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>device</DeviceID></Query>", 1)
	var contents struct {
		DeviceID string
		SumNum   int
		Items    []struct {
			DeviceID, Name string
			PTZType        int `xml:"Info>PTZType"`
		} `xml:"DeviceList>Item"`
	}
	if err := xml.Unmarshal(catalog, &contents); err != nil || contents.DeviceID != "device" || contents.SumNum != 3 || len(contents.Items) != 3 {
		t.Fatalf("invalid shared Catalog contents: %+v, %v", contents, err)
	}
	if contents.Items[0].PTZType != 1 || contents.Items[1].DeviceID != "detail-id" || contents.Items[1].Name != "Detail & crop" || contents.Items[1].PTZType != 0 || contents.Items[2].DeviceID != "wide-id" {
		t.Fatalf("wrong advertised channels: %+v", contents.Items)
	}
	control := sendMessage("<Control><CmdType>DeviceControl</CmdType><SN>2</SN><DeviceID>detail-id</DeviceID><PTZCmd>"+makePTZCmd(1, 30, 0, 0)+"</PTZCmd></Control>", 2)
	var result struct{ Result, Info string }
	if err := xml.Unmarshal(control, &result); err != nil || result.Result != "ERROR" || result.Info != "PTZ_NOT_CONFIGURED" || len(p.commands) != 0 {
		t.Fatalf("virtual channel reached physical controller: %+v, %v", result, err)
	}
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	setChannel := func(req *sip.Request, channel, tag string) {
		to := "<sip:" + channel + "@domain>"
		if tag != "" {
			to += ";tag=" + tag
		}
		req.RemoveHeader("To")
		req.AppendHeader(sip.NewHeader("To", to))
	}
	req := p.request(sip.INVITE, "virtual", "", sip.GenerateBranch(), 42)
	setChannel(req, "detail-id", "") // Via the registrar's Contact URI.
	req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
	p.send(t, req)
	p.expect(t, sip.INVITE, 100)
	answer := p.expect(t, sip.INVITE, 200)
	local, _ := answer.To().Params.Get("tag")
	ack := p.request(sip.ACK, "virtual", local, sip.GenerateBranch(), 42)
	setChannel(ack, "detail-id", local)
	p.send(t, ack)
	if original.Active() || !detail.Active() || wide.Active() {
		t.Fatal("request selected an unrelated branch")
	}
	publishTestKeyframe(t, detail)
	assertPSRTP(t, receiver, 100000011)
	bye := p.request(sip.BYE, "virtual", local, sip.GenerateBranch(), 43)
	setChannel(bye, "wide-id", local)
	p.send(t, bye)
	p.expect(t, sip.BYE, 481)
	if !detail.Active() {
		t.Fatal("mismatched channel ended an active dialog")
	}
	bye = p.request(sip.BYE, "virtual", local, sip.GenerateBranch(), 44)
	setChannel(bye, "detail-id", local)
	p.send(t, bye)
	p.expect(t, sip.BYE, 200)
	if detail.Active() {
		t.Fatal("BYE left a virtual media subscription")
	}
	p.cancel()
	p.register(t)
}
