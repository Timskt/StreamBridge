package gb28181

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"streambridge/internal/status"
)

// TCP_INFO_v0 in mstcpip.h. Keep the 64-bit byte counters aligned even on
// 32-bit targets. WSAIoctl runs synchronously against the connected socket.
type tcpInfoV0 struct {
	state, mss                                                                uint32
	connectionMS                                                              uint64
	timestamps                                                                uint8
	rttUS, minRTTUS, inFlight, cwnd, sendWindow, receiveWindow, receiveBuffer uint32
	out, in                                                                   uint64
	reordered, retransmitted, fastRetransmits, duplicateACKs, timeouts        uint32
	synRetransmits                                                            uint8
	_                                                                         [3]byte
}

func sampleTCP(fd uintptr) *status.TCPSample {
	const sioTCPInfo = syscall.IOC_INOUT | syscall.IOC_VENDOR | 39
	var version, returned uint32
	var info tcpInfoV0
	size := uint32(unsafe.Sizeof(info))
	err := windows.WSAIoctl(windows.Handle(fd), sioTCPInfo, (*byte)(unsafe.Pointer(&version)), 4,
		(*byte)(unsafe.Pointer(&info)), size, &returned, nil, 0)
	if err != nil || returned != size {
		return nil
	}
	// Windows reports Cwnd in bytes and TimeoutEpisodes cumulatively.
	return &status.TCPSample{
		SendMSSBytes: new(info.mss), CongestionWindowBytes: new(uint64(info.cwnd)),
		Timeouts: new(info.timeouts), RTTUS: info.rttUS, SendWindowBytes: new(info.sendWindow),
		RetransmittedBytes: uint64(info.retransmitted), BytesInFlight: new(info.inFlight)}
}
