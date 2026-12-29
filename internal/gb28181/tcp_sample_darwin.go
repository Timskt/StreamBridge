package gb28181

import (
	"golang.org/x/sys/unix"

	"streambridge/internal/status"
)

func sampleTCP(fd uintptr) *status.TCPSample {
	info, err := unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	if err != nil {
		return nil
	}
	return &status.TCPSample{
		SendMSSBytes: new(info.Maxseg), CongestionWindowBytes: new(uint64(info.Snd_cwnd)),
		RTTUS: info.Srtt * 1000, SendWindowBytes: new(info.Snd_wnd),
		RetransmittedBytes: info.Txretransmitbytes}
}
