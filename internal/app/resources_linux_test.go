package app

import (
	"net"
	"os"
	"testing"
)

func TestResourceStatusLinuxRollupSeparatesAnonymousAndPrivate(t *testing.T) {
	const before = `1234-ffff ---p 00000000 00:00 0 [rollup]
Rss:               20480 kB
Pss:               10752 kB
Shared_Clean:      14336 kB
Private_Clean:         0 kB
Private_Dirty:      6144 kB
Anonymous:          6144 kB
Private_Hugetlb:       0 kB
Swap:                  0 kB
`
	const after = `1234-ffff ---p 00000000 00:00 0 [rollup]
Rss:               20480 kB
Pss:               11776 kB
Shared_Clean:      12288 kB
Private_Clean:      2048 kB
Private_Dirty:      6144 kB
Anonymous:          6144 kB
Private_Hugetlb:       0 kB
Swap:                  0 kB
`
	rss, private, anonymous := parseMemoryRollup([]byte(before))
	if rss != 20 || private != 6 || anonymous != 6 {
		t.Fatalf("shared executable: rss=%v private=%v anonymous=%v", rss, private, anonymous)
	}
	rss, private, anonymous = parseMemoryRollup([]byte(after))
	if rss != 20 || private != 8 || anonymous != 6 {
		t.Fatalf("privately mapped executable: rss=%v private=%v anonymous=%v", rss, private, anonymous)
	}
	rss, private, anonymous = parseMemoryRollup([]byte("Rss: 20480 kB\nAnonymous: truncated"))
	if rss != 0 || private != 0 || anonymous != 0 {
		t.Fatalf("incomplete kernel report: rss=%v private=%v anonymous=%v", rss, private, anonymous)
	}
}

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
