package app

import (
	"golang.org/x/sys/windows"
	"net"
	"testing"
)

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
