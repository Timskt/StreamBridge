package gb28181

import "testing"

func TestParseOffer(t *testing.T) {
	offer, err := ParseOffer([]byte("v=0\r\nc=IN IP4 192.0.2.20\r\nm=video 6000 RTP/AVP 96\r\ny=0100000011\r\n"), "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if offer.RemoteIP != "192.0.2.20" || offer.RemotePort != 6000 || offer.PayloadType != 96 || offer.SSRC != 100000011 {
		t.Fatalf("unexpected offer: %+v", offer)
	}
}

func TestParseOfferRejectsBroadcastMediaAddress(t *testing.T) {
	body := []byte("v=0\r\nc=IN IP4 255.255.255.255\r\nm=video 6000 RTP/AVP 96\r\ny=0100000011\r\n")
	if _, err := ParseOffer(body, "192.0.2.1"); err == nil {
		t.Fatal("expected broadcast media address to be rejected")
	}
}

func TestParseOfferRejectsNonPSVideoPayload(t *testing.T) {
	body := []byte("v=0\r\nc=IN IP4 192.0.2.20\r\nm=video 6000 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\ny=0100000011\r\n")
	if _, err := ParseOffer(body, "192.0.2.1"); err == nil {
		t.Fatal("expected non-PS video payload to be rejected")
	}
}

func TestOfferSelectsOnlyOfferedPSOverUDP(t *testing.T) {
	for _, offer := range []string{
		"m=video 6000 TCP/RTP/AVP 96",
		"m=video 6000 TCP/RTP/AVP 96\r\na=setup:active",
		"m=video 6000 TCP/RTP/AVP 96\r\na=setup:passive\r\na=connection:existing",
		"m=video 6000 RTP/AVP 97\r\na=rtpmap:103 PS/90000",
		"a=inactive\r\nm=video 6000 RTP/AVP 96",
	} {
		if _, err := ParseOffer([]byte(offer), "127.0.0.1"); err == nil {
			t.Errorf("unexpectedly accepted %q", offer)
		}
	}
	body := []byte("m=video 6000 RTP/AVP 96 103\r\na=rtpmap:96 H264/90000\r\na=rtpmap:103 PS/90000\r\nm=audio 7000 RTP/AVP 8\r\nc=IN IP4 192.0.2.11\r\ny=0100000011\r\n")
	got, err := ParseOffer(body, "127.0.0.1")
	if err != nil || got.PayloadType != 103 || got.RemoteIP != "127.0.0.1" || got.SSRC != 100000011 {
		t.Fatalf("unexpected PS selection: %+v, %v", got, err)
	}
}

func TestParseOfferRejectsInvalidSSRC(t *testing.T) {
	body := []byte("v=0\r\nc=IN IP4 192.0.2.20\r\nm=video 6000 RTP/AVP 96\r\ny=not-a-number\r\n")
	if _, err := ParseOffer(body, "192.0.2.1"); err == nil {
		t.Fatal("expected invalid SSRC to be rejected")
	}
}

func TestBuildAnswerUsesNegotiatedPayloadType(t *testing.T) {
	answer := string(BuildAnswer("device", "192.0.2.10", 30000, "0100000011", 103, "recvonly"))
	if !contains(answer, "m=video 30000 RTP/AVP 103") || !contains(answer, "a=rtpmap:103 PS/90000") {
		t.Fatalf("answer did not match negotiated payload type: %s", answer)
	}
}

func TestBuildAnswer(t *testing.T) {
	answer := string(BuildAnswer("device", "192.0.2.10", 30000, "0100000011", 96, "recvonly"))
	for _, expected := range []string{"m=video 30000 RTP/AVP 96", "a=rtpmap:96 PS/90000", "y=0100000011"} {
		if !contains(answer, expected) {
			t.Fatalf("answer missing %q: %s", expected, answer)
		}
	}
}

func contains(value, part string) bool {
	for i := 0; i+len(part) <= len(value); i++ {
		if value[i:i+len(part)] == part {
			return true
		}
	}
	return false
}
