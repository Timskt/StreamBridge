package app

import (
	"net"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsPrivateWorkingSet(t *testing.T) {
	if unsafe.Sizeof(vmCountersEx2{}) != 14*unsafe.Sizeof(uintptr(0)) {
		t.Fatal("incorrect VM_COUNTERS_EX2 layout")
	}
	var sample ResourceStatus
	readWindowsMemory(&sample)
	if sample.PrivateMiB <= 0 || sample.RSSMiB <= 0 || sample.PrivateRSSMiB > sample.RSSMiB ||
		sample.PeakRSSMiB < sample.RSSMiB || sample.PeakPrivateMiB < sample.PrivateMiB {
		t.Fatalf("unexpected Windows memory sample: %+v", sample)
	}
}

func TestWindowsProcessResourceEndpoints(t *testing.T) {
	pid := windows.GetCurrentProcessId()
	before := processEndpoints(pid)
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	after := processEndpoints(pid)
	if before == nil || after == nil || *after < *before+2 {
		t.Fatal("TCP listener or UDP binding missing")
	}
	if processThreads(pid) < 1 {
		t.Fatal("missing process thread count")
	}
}
