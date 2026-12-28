package app

import (
	"net"
	"os"
	"testing"
)

func TestDescriptorCountsAcrossBatches(t *testing.T) {
	// Keep the network poller alive throughout both samples.
	listen := func() net.PacketConn {
		t.Helper()
		conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	listen()
	before, sockets := descriptorCounts()
	if sockets < 1 || before < sockets {
		t.Fatalf("invalid initial counts: fds=%d sockets=%d", before, sockets)
	}
	for range 130 {
		file, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
	}
	extra := listen()
	if fds, open := descriptorCounts(); fds != before+131 || open != sockets+1 {
		t.Fatalf("after opening 130 files and a socket: fd delta %d, socket delta %d", fds-before, open-sockets)
	}
	if err := extra.Close(); err != nil {
		t.Fatal(err)
	}
	if fds, open := descriptorCounts(); fds != before+130 || open != sockets {
		t.Fatalf("after closing socket: fd delta %d, socket delta %d", fds-before, open-sockets)
	}
}
