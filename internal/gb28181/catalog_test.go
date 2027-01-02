package gb28181

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func startCatalogPlatform(t *testing.T, views int) (*testPlatform, config.Platform, map[string]Channel) {
	t.Helper()
	target := config.Platform{
		ID: "platform", ServerID: "34020000002000000001", Domain: "3402000000", Name: "入口主画面",
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000002", RegistrationID: "34020000001320000003",
		Username: "shared-auth", Password: sip.GenerateTagN(16), RegisterExpires: 60, KeepaliveSeconds: 60,
	}
	channels := make(map[string]Channel, views)
	for i := range views {
		id := fmt.Sprintf("view-%02d", i)
		target.VirtualChannels = append(target.VirtualChannels, id)
		channels[id] = Channel{ID: fmt.Sprintf("340200000013200001%02d", i), Name: fmt.Sprintf("侧门 & <区域 %02d>", i), Fanout: media.NewFanout(1)}
	}
	p := startPlatformWithChannels(t, 2*time.Second, media.NewFanout(1), target, channels)
	p.register(t)
	return p, target, channels
}

func sendCatalogQuery(t *testing.T, p *testPlatform, target config.Platform) {
	t.Helper()
	query := p.request(sip.MESSAGE, "catalog", "", sip.GenerateBranch(), 3)
	query.Recipient.User = target.RegistrationUser()
	query.RemoveHeader("From")
	query.AppendHeader(sip.NewHeader("From", "<sip:"+target.ServerID+"@"+target.Domain+">;tag=catalog"))
	query.RemoveHeader("To")
	query.AppendHeader(sip.NewHeader("To", "<sip:"+target.DeviceID+"@"+target.Domain+">"))
	query.SetBody([]byte("<Query><CmdType>Catalog</CmdType><SN>23456</SN><DeviceID>" + target.DeviceID + "</DeviceID></Query>"))
	p.send(t, query)
}

func TestLargeSharedCatalogOnWire(t *testing.T) {
	for _, challenge := range []int{0, 401, 407} {
		t.Run(fmt.Sprint(challenge), func(t *testing.T) {
			p, target, channels := startCatalogPlatform(t, 32)
			sendCatalogQuery(t, p, target)
			authHeader, challengeHeader := "Authorization", "WWW-Authenticate"
			if challenge == 407 {
				authHeader, challengeHeader = "Proxy-Authorization", "Proxy-Authenticate"
			}
			var acknowledged bool
			var items, pages, largest, challenges int
			var lastChallenge *sip.Request
			for !acknowledged || items < len(channels)+1 {
				msg := p.read(t)
				if res, ok := msg.(*sip.Response); ok {
					if acknowledged || res.StatusCode != 200 || res.CSeq().MethodName != sip.MESSAGE || res.CSeq().SeqNo != 3 {
						t.Fatal("unexpected Catalog query response")
					}
					acknowledged = true
					continue
				}
				req := msg.(*sip.Request)
				if req.Method != sip.MESSAGE || req.From().Address.User != target.RegistrationUser() || req.To().Address.User != target.ServerID || req.Recipient.User != target.ServerID {
					t.Fatal("Catalog reply used the wrong platform identity")
				}
				largest = max(largest, len(req.String()))
				if challenge != 0 && headerValue(req, authHeader) == "" {
					lastChallenge = req
					challenges++
					if challenges > len(channels)+3 {
						t.Fatal("unbounded Catalog retries")
					}
					res := sip.NewResponseFromRequest(req, challenge, "Digest required", nil)
					res.AppendHeader(sip.NewHeader(challengeHeader, `Digest realm="3402000000", nonce="`+strings.Repeat("a", 40)+`", qop="auth"`))
					p.send(t, res)
					continue
				}
				if challenge != 0 {
					cred, err := digest.ParseCredentials(headerValue(req, authHeader))
					if err != nil || cred.Username != target.Username || cred.URI != req.Recipient.String() || lastChallenge == nil || *lastChallenge.CallID() != *req.CallID() || lastChallenge.CSeq().SeqNo+1 != req.CSeq().SeqNo || !slices.Equal(lastChallenge.Body(), req.Body()) {
						t.Fatal("Catalog Digest retry changed its identity or page")
					}
					lastChallenge = nil
				}
				var page struct {
					CmdType, DeviceID, SN string
					SumNum                int
					List                  struct {
						Num   int `xml:"Num,attr"`
						Items []struct {
							DeviceID, Name string
							PTZType        int `xml:"Info>PTZType"`
						} `xml:"Item"`
					} `xml:"DeviceList"`
				}
				if err := xml.Unmarshal(req.Body(), &page); err != nil || page.CmdType != "Catalog" || page.SN != "23456" || page.DeviceID != target.DeviceID || page.SumNum != len(channels)+1 || page.List.Num == 0 || page.List.Num != len(page.List.Items) {
					t.Fatalf("invalid Catalog page %d: %v", pages, err)
				}
				for _, item := range page.List.Items {
					id, name, ptz := target.ChannelID, target.Name, 1
					if items > 0 {
						if items > len(channels) {
							t.Fatal("Catalog sent excess entries")
						}
						channel := channels[target.VirtualChannels[items-1]]
						id, name, ptz = channel.ID, channel.Name, 0
					}
					if item.DeviceID != id || item.Name != name || item.PTZType != ptz {
						t.Fatalf("Catalog advertised the wrong entry %d", items)
					}
					items++
				}
				pages++
				if pages == 1 {
					// A query describes one snapshot, even when a later reload
					// removes all shared views before we ACK the first page.
					cfg := p.manager.targets[0].cfg
					cfg.VirtualChannels = nil
					binding := Binding{ID: "camera", Control: p.manager.controller("camera"), Fanout: p.fanout, Targets: []config.Platform{cfg}}
					if err := p.manager.ReplaceBindings([]Binding{binding}); err != nil {
						t.Fatal(err)
					}
				}
				p.send(t, sip.NewResponseFromRequest(req, 200, "OK", nil))
			}
			if largest > sip.UDPMTUSize-200 || pages < 2 || p.fanout.Active() {
				t.Fatal("Catalog exceeded the UDP budget or started a media subscription")
			}
			p.waitSignaling(t, status.GBSignaling{Registrations: 1, CatalogQueries: 1, CatalogResponses: 1})
			t.Logf("%d items in %d pages, %d challenges, largest SIP datagram %d bytes", items, pages, challenges, largest)
			p.cancel()
			p.register(t)
		})
	}
}

func TestCatalogFailureAfterFirstPage(t *testing.T) {
	p, target, _ := startCatalogPlatform(t, 32)
	sendCatalogQuery(t, p, target)
	pages := 0
	for range 3 {
		switch msg := p.read(t).(type) {
		case *sip.Response:
			if msg.StatusCode != 200 || msg.CSeq().MethodName != sip.MESSAGE {
				t.Fatal("expected a successful query acknowledgement")
			}
		case *sip.Request:
			pages++
			if msg.Method != sip.MESSAGE || !bytes.Contains(msg.Body(), []byte("Catalog")) {
				t.Fatal("expected a Catalog response")
			}
			if pages == 1 {
				p.send(t, sip.NewResponseFromRequest(msg, 200, "OK", nil))
			} else {
				p.waitSignaling(t, status.GBSignaling{Registrations: 1, CatalogQueries: 1})
				p.send(t, sip.NewResponseFromRequest(msg, 500, "Page rejected", nil))
			}
		}
	}
	p.waitSignaling(t, status.GBSignaling{Registrations: 1, CatalogQueries: 1, CatalogFailures: 1})
	p.cancel()
	p.register(t)
}

func TestStopDuringCatalogPageOnWire(t *testing.T) {
	p, target, _ := startCatalogPlatform(t, 32)
	sendCatalogQuery(t, p, target)
	var pending *sip.Request
	for range 2 {
		switch msg := p.read(t).(type) {
		case *sip.Response:
			if msg.StatusCode != 200 || msg.CSeq().MethodName != sip.MESSAGE {
				t.Fatal("query was not acknowledged")
			}
		case *sip.Request:
			if pending != nil || msg.Method != sip.MESSAGE {
				t.Fatal("expected only the first Catalog page")
			}
			pending = msg
		}
	}
	if pending == nil {
		t.Fatal("missing first Catalog page")
	}
	// Leave the first page unanswered. Shutdown must cancel that request,
	// drain its worker and unregister without waiting for the page deadline.
	p.cancel()
	unregister := p.read(t).(*sip.Request)
	if unregister.Method != sip.REGISTER || headerValue(unregister, "Expires") != "0" {
		t.Fatal("Catalog sent another page during shutdown")
	}
	p.send(t, sip.NewResponseFromRequest(unregister, 200, "OK", nil))
	select {
	case <-p.done:
	case <-time.After(time.Second):
		t.Fatal("pending Catalog delayed shutdown")
	}
}

func TestCatalogRenameKeepsLiveDialogOnWire(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	registration := p.read(t).(*sip.Request)
	p.send(t, sip.NewResponseFromRequest(registration, 200, "OK", nil))
	waitScheduledTargetState(t, p.manager, "registered")
	target := p.manager.targets[0]
	binding := Binding{ID: "camera", Fanout: p.fanout, Control: p.manager.controller("camera"), Targets: []config.Platform{target.cfg}}
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "rename", sip.GenerateBranch(), receiver)
	answer := p.expect(t, sip.INVITE, 200)
	tag, _ := answer.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "rename", tag, sip.GenerateBranch(), 42))
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	for frame, name := range []string{"", "码头 & 仓库", "货场", ""} {
		binding.Targets[0].Name = name
		if err := p.manager.ReplaceBindings([]Binding{binding}); err != nil {
			t.Fatal(err)
		}
		if p.manager.targets[0] != target || !p.fanout.Active() {
			t.Fatal("changing a Catalog label replaced the registration or closed a live dialog")
		}
		body := exchangePlatformMessage(t, p, "<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>device</DeviceID></Query>", uint32(frame+1))
		var response struct {
			Name string `xml:"DeviceList>Item>Name"`
		}
		if name == "" {
			name = target.cfg.ChannelID
		}
		if err := xml.Unmarshal(body, &response); err != nil || response.Name != name {
			t.Fatal("reloaded name did not reach Catalog")
		}
		nalu := []byte{0x65, byte(frame + 1)}
		pts := int64(frame+1) * 3600
		if err := mux.MuxAndPublish(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, Random: true, PTS90k: pts, DTS90k: pts}, p.fanout); err != nil {
			t.Fatal(err)
		}
		if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		packet := readPlaybackPacket(t, receiver, false)
		if packet.SSRC != 100000011 || packet.SequenceNumber != uint16(frame) || packet.Timestamp != uint32(pts) || !bytes.HasSuffix(packet.Payload, nalu) {
			t.Fatal("Catalog rename disrupted RTP timeline or payload")
		}
	}
	p.send(t, p.request(sip.BYE, "rename", tag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	p.cancel()
	cleanup := p.read(t).(*sip.Request)
	if *cleanup.CallID() != *registration.CallID() || cleanup.CSeq().SeqNo != 2 || headerValue(cleanup, "Expires") != "0" {
		t.Fatal("Catalog rename did not preserve registration identity and sequence")
	}
	p.send(t, sip.NewResponseFromRequest(cleanup, 200, "OK", nil))
}
