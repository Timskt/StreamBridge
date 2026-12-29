package gb28181

import (
	"unsafe"

	"golang.org/x/sys/unix"

	"streambridge/internal/status"
)

func sampleTCP(fd uintptr) *status.TCPSample {
	// Older kernels return a prefix. Inspect its size so a missing snd_wnd
	// is never reported as an advertised zero window.
	var info unix.TCPInfo
	size := uint32(unsafe.Sizeof(info))
	_, _, errno := unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.IPPROTO_TCP, unix.TCP_INFO,
		uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)), 0)
	if errno != 0 || uintptr(size) < unsafe.Offsetof(info.Bytes_retrans)+unsafe.Sizeof(info.Bytes_retrans) {
		return nil
	}
	// Linux reports cwnd in segments. Widen before multiplying and keep
	// the RTO backoff exponent separate from a cumulative timeout count.
	sample := &status.TCPSample{
		SendMSSBytes: new(info.Snd_mss), CongestionWindowBytes: new(uint64(info.Snd_cwnd) * uint64(info.Snd_mss)),
		Backoff: new(info.Backoff), RTTUS: info.Rtt, RetransmittedBytes: info.Bytes_retrans,
		UnackedSegments: new(info.Unacked), UnsentBytes: new(info.Notsent_bytes)}
	if uintptr(size) >= unsafe.Offsetof(info.Snd_wnd)+unsafe.Sizeof(info.Snd_wnd) {
		sample.SendWindowBytes = new(info.Snd_wnd)
	}
	return sample
}
