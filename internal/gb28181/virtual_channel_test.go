package gb28181

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestReloadUpdatesLiveCatalogStatusAndSharedFilterAlias(t *testing.T) {
	main, detail := media.NewFanout(8), media.NewFanout(8)
	target := config.Platform{ID: "platform", ServerID: "server", Domain: "domain", DeviceID: "device", ChannelID: "channel", RegistrationID: "aor", RegisterExpires: 60, KeepaliveSeconds: 60}
	p := startPlatformWithChannels(t, 2*time.Second, main, target, nil)
	p.register(t)
	m := p.manager
	original := m.targets[0]
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "catalog", sip.GenerateBranch(), receiver)
	answer := p.expect(t, sip.INVITE, 200)
	tag, _ := answer.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "catalog", tag, sip.GenerateBranch(), 42))
	detailChannel := Channel{ID: "detail-id", Name: "Detail", Fanout: detail}
	binding := Binding{
		ID: "camera", Fanout: main, Control: m.controller("camera"), Targets: []config.Platform{original.cfg},
		Outputs:  map[string]*media.Fanout{"first": main, "alias": main},
		Channels: map[string]Channel{"crop": detailChannel, "renamed": detailChannel},
	}
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	detailReceiver := listenUDPAt(t, 0)
	defer detailReceiver.Close()
	detailRequest := func(method sip.RequestMethod, tag string, seq uint32) *sip.Request {
		req := p.request(method, "catalog-detail", tag, sip.GenerateBranch(), seq)
		req.To().Address.User = detailChannel.ID
		to := req.To()
		req.RemoveHeader("To")
		req.AppendHeader(to)
		if method == sip.INVITE {
			req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=recvonly\r\ny=0100000011\r\n", detailReceiver.LocalAddr().(*net.UDPAddr).Port)))
		}
		return req
	}

	var detailTag string
	for frame, route := range []struct {
		filter, view string
		disabled     bool
	}{{"first", "crop", false}, {"alias", "renamed", false}, {"alias", "renamed", true}, {"alias", "renamed", false}, {"", "", false}} {
		var views []string
		if route.view != "" {
			views = []string{route.view}
			channel := detailChannel
			channel.Disabled = route.disabled
			if channel.Disabled {
				channel.Fanout = nil
			}
			binding.Channels[route.view] = channel
		}
		binding.Targets[0].Filter = route.filter
		binding.Targets[0].VirtualChannels = slices.Clone(views)
		if err := m.ReplaceBindings([]Binding{binding}); err != nil {
			t.Fatal(err)
		}
		if len(views) > 0 {
			binding.Targets[0].VirtualChannels[0] = "caller-changed"
		}
		if route.disabled {
			views = nil
			if detail.Active() {
				t.Fatal("the disabled view retained its media subscription")
			}
			p.send(t, detailRequest(sip.BYE, detailTag, 43))
			p.expect(t, sip.BYE, 481)
			p.send(t, detailRequest(sip.INVITE, "", 44))
			p.expect(t, sip.INVITE, 404)
		}
		pts := int64(frame+1) * 3600
		nalu := []byte{0x65, byte(frame + 1)}
		if err := mux.MuxAndPublish(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, PTS90k: pts, DTS90k: pts, Random: true}, main); err != nil {
			t.Fatal(err)
		}
		if err := receiver.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		packet := readPlaybackPacket(t, receiver, false)
		if packet.SSRC != 100000011 || packet.SequenceNumber != uint16(frame) || packet.Timestamp != uint32(pts) || !packet.Marker || !bytes.HasSuffix(packet.Payload, nalu) {
			t.Fatal("configuration edit disrupted the live dialog or delivered stale media")
		}
		state := m.Snapshot().Sources[0].Targets[0]
		if state.Generation != original.generation || state.Filter != route.filter || !slices.Equal(state.VirtualChannels, views) {
			t.Fatalf("live route status disagrees with applied filter %q and views %v: %+v", route.filter, views, state)
		}
		if len(views) > 0 {
			state.VirtualChannels[0] = "reader-changed"
			if !slices.Equal(m.Snapshot().Sources[0].Targets[0].VirtualChannels, views) {
				t.Fatal("snapshot retained a writable reference to the live channel list")
			}
		}
		body := fmt.Sprintf("<Query><CmdType>Catalog</CmdType><SN>%d</SN><DeviceID>device</DeviceID></Query>", frame+1)
		catalog := exchangePlatformMessage(t, p, body, uint32(frame+1))
		var contents struct {
			Items []struct{ DeviceID string } `xml:"DeviceList>Item"`
		}
		if err := xml.Unmarshal(catalog, &contents); err != nil || len(contents.Items) != len(views)+1 ||
			contents.Items[0].DeviceID != "channel" || len(views) > 0 && contents.Items[1].DeviceID != "detail-id" {
			t.Fatalf("SIP Catalog disagrees with applied views %v: %+v, %v", views, contents, err)
		}
		if frame == 0 || frame == 3 {
			seq := uint32(frame + 45)
			p.send(t, detailRequest(sip.INVITE, "", seq))
			p.expect(t, sip.INVITE, 100)
			answer := p.expect(t, sip.INVITE, 200)
			detailTag, _ = answer.To().Params.Get("tag")
			p.send(t, detailRequest(sip.ACK, detailTag, seq))
			publishTestKeyframe(t, detail)
			assertPSRTP(t, detailReceiver, 100000011)
		}
	}
	p.send(t, p.request(sip.BYE, "catalog", tag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	if main.Active() || detail.Active() {
		t.Fatal("route updates leaked an input subscription")
	}
	p.cancel()
	p.register(t)
}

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
	catalog := exchangePlatformMessage(t, p, "<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>device</DeviceID></Query>", 1)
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
	control := exchangePlatformMessage(t, p, "<Control><CmdType>DeviceControl</CmdType><SN>2</SN><DeviceID>detail-id</DeviceID><PTZCmd>"+makePTZCmd(1, 30, 0, 0)+"</PTZCmd></Control>", 2)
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
	badACK := p.request(sip.ACK, "virtual", local, sip.GenerateBranch(), 42)
	p.send(t, badACK) // Explicit primary channel, despite valid dialog tags.
	badBYE := p.request(sip.BYE, "virtual", local, sip.GenerateBranch(), 43)
	p.send(t, badBYE)
	p.expect(t, sip.BYE, 481)
	if got := p.manager.Snapshot().Sources[0].Targets[0].PendingACKs; got != 1 {
		t.Fatal("explicit primary channel ACK confirmed a virtual dialog")
	}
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

func exchangePlatformMessage(t *testing.T, p *testPlatform, body string, seq uint32) []byte {
	t.Helper()
	req := p.request(sip.MESSAGE, "message", "", sip.GenerateBranch(), seq)
	req.SetBody([]byte(body))
	p.send(t, req)
	var result []byte
	for range 2 {
		switch msg := p.read(t).(type) {
		case *sip.Response:
			if msg.CSeq().MethodName != sip.MESSAGE || msg.StatusCode != 200 {
				t.Fatalf("MESSAGE status %s %d", msg.CSeq().MethodName, msg.StatusCode)
			}
		case *sip.Request:
			if msg.Method != sip.MESSAGE {
				t.Fatalf("expected a MESSAGE reply, got %s", msg.Method)
			}
			result = msg.Body()
			p.send(t, sip.NewResponseFromRequest(msg, 200, "OK", nil))
		}
	}
	return result
}
