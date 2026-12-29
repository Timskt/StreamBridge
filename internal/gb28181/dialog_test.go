package gb28181

import (
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestCancelReplayExpiresAndCannotEndReplacement(t *testing.T) {
	r := newDialogRegistry()
	now := time.Now()
	target := &targetState{generation: 1}
	request := func(method sip.RequestMethod, branch string) *sip.Request {
		req := makeDialogRequest(method, "shared", "", "remote", 42)
		req.RemoveHeader("To")
		req.AppendHeader(sip.NewHeader("To", "<sip:device@test>"))
		req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP 127.0.0.1:5060;branch="+branch))
		return req
	}
	begin := func(branch string) *pendingInvite {
		t.Helper()
		p, err := inviteIdentity(request(sip.INVITE, branch), target)
		if err != nil || !r.begin(p) {
			t.Fatal("failed to start INVITE", err)
		}
		return p
	}
	branch := sip.GenerateBranch()
	cancel := request(sip.CANCEL, branch)
	first := begin(branch)
	tag := r.cancel(cancel, target, now)
	if tag == "" || r.finish(first, nil) {
		t.Fatal("the original INVITE survived CANCEL")
	}
	replacement := begin(sip.GenerateBranch())
	if r.cancel(cancel, target, now.Add(sip.Timer_J-time.Nanosecond)) != tag || !r.finish(replacement, nil) {
		t.Fatal("retransmission altered a replacement INVITE")
	}
	if r.cancel(cancel, &targetState{generation: 2}, now) != "" || r.cancel(cancel, target, now.Add(sip.Timer_J)) != "" {
		t.Fatal("CANCEL response survived a generation change or the end of Timer J")
	}
	for range cancelHistorySize {
		branch := sip.GenerateBranch()
		begin(branch)
		if r.cancel(request(sip.CANCEL, branch), target, now) == "" {
			t.Fatal("failed to cancel a new transaction")
		}
	}
	if r.cancel(cancel, target, now) != "" || len(r.pending) != 0 || len(r.entries) != 0 {
		t.Fatal("CANCEL history failed to evict the oldest transaction or retained live state")
	}
}

func TestDialogMatchesCallIDTagsAndCSeq(t *testing.T) {
	registry := newDialogRegistry()
	target := &targetState{sourceID: "source", cfg: config.Platform{ID: "target", Server: "192.0.2.10:5060", DeviceID: "device"}, fanout: media.NewFanout(1)}
	invite := &pendingInvite{id: inviteID{target: target, callID: "call-1", remoteTag: "remote-tag"}, sequence: 42}
	entry := &dialogEntry{id: dialogID{inviteID: invite.id, localTag: "local-tag"}, inviteCSeq: invite.sequence, acked: make(chan struct{})}
	if !registry.begin(invite) || !registry.finish(invite, entry) {
		t.Fatal("could not establish dialog")
	}
	ack := makeDialogRequest(sip.ACK, "call-1", "local-tag", "remote-tag", 42)
	ack.From().Params[0].K = "Tag"
	ack.To().Params[0].K = "TAG"
	if err := registry.Ack(ack, target); err != nil {
		t.Fatal(err)
	}
	if registry.remove(entry, true) {
		t.Fatal("ACK timeout removed an acknowledged dialog")
	}
	if _, err := registry.Close(makeDialogRequest(sip.BYE, "call-1", "local-tag", "remote-tag", 42), target); err == nil {
		t.Fatal("BYE reused the INVITE CSeq")
	}
	inviteTarget := &targetState{cfg: config.Platform{ID: "target", DeviceID: "device"}, fanout: media.NewFanout(1)}
	if _, err := registry.Close(makeDialogRequest(sip.BYE, "call-1", "local-tag", "remote-tag", 42), inviteTarget); err == nil {
		t.Fatal("BYE CSeq must advance beyond INVITE")
	}
	wrongTag := makeDialogRequest(sip.BYE, "call-1", "local-tag", "other-tag", 43)
	if _, err := registry.Close(wrongTag, target); err == nil {
		t.Fatal("wrong remote tag matched a dialog")
	}
	if _, err := registry.Close(makeDialogRequest(sip.BYE, "call-1", "Local-tag", "remote-tag", 43), target); err == nil {
		t.Fatal("dialog tag values must be case-sensitive")
	}
	wrongCSeq := makeDialogRequest(sip.ACK, "call-1", "local-tag", "remote-tag", 41)
	if err := registry.Ack(wrongCSeq, target); err == nil {
		t.Fatal("wrong ACK CSeq matched an INVITE")
	}
	bye := makeDialogRequest(sip.BYE, "call-1", "local-tag", "remote-tag", 43)
	if _, err := registry.Close(bye, target); err != nil {
		t.Fatal(err)
	}
}

func makeDialogRequest(method sip.RequestMethod, callID, localTag, remoteTag string, cseq uint32) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: "device", Host: "platform"})
	req.AppendHeader(sip.NewHeader("Call-ID", callID))
	req.AppendHeader(sip.NewHeader("From", "<sip:platform@test>;tag="+remoteTag))
	req.AppendHeader(sip.NewHeader("To", "<sip:device@test>;tag="+localTag))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: cseq, MethodName: method})
	return req
}
