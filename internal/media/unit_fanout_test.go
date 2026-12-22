package media

import (
	"context"
	"testing"
)

func TestUnitAndPSSubscribersHaveIndependentBranches(t *testing.T) {
	f := NewLimitedFanout(Limits{QueueSize: 4, MaxSessions: 2})
	units, ok := f.SubscribeUnits(context.Background())
	if !ok {
		t.Fatal("could not subscribe to codec access units")
	}
	ps := f.Subscribe(context.Background())
	defer units.Stop()
	defer ps.Stop()
	unit := AccessUnit{Codec: CodecH265, NALUs: [][]byte{{0x26, 1, 2}}, PTS90k: 123456, Random: true}
	f.PublishUnit(unit)
	frame := <-units.C
	if frame.Unit == nil || frame.Unit.Codec != CodecH265 || frame.Unit.PTS90k != unit.PTS90k || !frame.Random {
		t.Fatal("lost codec metadata")
	}
	frame.Release()
	if len(ps.C) != 0 {
		t.Fatal("unit branch leaked into the PS branch")
	}
	if pts, ok := f.LastPTS(); !ok || pts != unit.PTS90k {
		t.Fatal("unit-only publication lost its full timestamp")
	}
	f.Publish(PSFrame{Codec: CodecH264, Payload: []byte{1, 2, 3}, Timestamp90k: 7})
	if got := <-ps.C; len(got.Payload) != 3 {
		t.Fatal("PS branch lost its payload")
	}
	if len(units.C) != 0 {
		t.Fatal("PS branch leaked into the unit branch")
	}
	if !f.Active() || !f.PSActive() || !f.UnitsActive() {
		t.Fatal("active branch counts are wrong")
	}
}

func TestReserveUnitsStartsOnlyCodecBranch(t *testing.T) {
	f := NewFanout(4)
	sub, ok := f.ReserveUnits(context.Background())
	if !ok {
		t.Fatal("could not reserve codec access unit subscriber")
	}
	defer sub.Stop()
	if f.UnitsActive() || f.PSActive() {
		t.Fatal("reservation started a media branch before activation")
	}
	sub.Start()
	if !f.UnitsActive() || f.PSActive() {
		t.Fatal("reservation activated the wrong media branch")
	}
	f.PublishUnit(AccessUnit{Codec: CodecH264, Random: true, NALUs: [][]byte{{0x65, 1}}})
	frame := <-sub.C
	if frame.Unit == nil || !frame.Random {
		t.Fatal("reserved codec branch did not receive its access unit")
	}
	frame.Release()
}

func TestFlushKeepsSubscribersActiveAndDiscardsQueues(t *testing.T) {
	f := NewFanout(4)
	sub := f.Subscribe(context.Background())
	f.Publish(PSFrame{Payload: []byte{1}})
	if len(sub.C) != 1 {
		t.Fatal("missing queued payload")
	}
	f.Flush()
	if len(sub.C) != 0 || !f.Active() {
		t.Fatal("flush changed active state or retained data")
	}
	f.Publish(PSFrame{Payload: []byte{2}, Random: true})
	frame := <-sub.C
	if !frame.Discontinuity || !frame.RecoveryRequired {
		t.Fatal("flush did not mark the next frame as a recovery boundary")
	}
	frame.Release()
	f.Publish(PSFrame{Payload: []byte{3}, Random: true})
	frame = <-sub.C
	if frame.Discontinuity || frame.RecoveryRequired {
		t.Fatal("flush recovery boundary was repeated")
	}
	frame.Release()
}
