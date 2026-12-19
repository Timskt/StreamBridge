package media

const videoClock = int64(90000)

func NormalizePTS(previous, current int64) int64 {
	if previous == 0 {
		return current
	}
	// RTP timestamps are unsigned 32-bit values. Extend a wrapped value into
	// the same monotonic timeline as the previous timestamp.
	const half = uint64(1 << 31)
	prev := uint64(previous)
	cur := uint64(current) & 0xffffffff
	base := prev &^ 0xffffffff
	candidate := base | cur
	if candidate+half < prev {
		candidate += 1 << 32
	} else if candidate > prev+half {
		candidate -= 1 << 32
	}
	return int64(candidate)
}

func MillisecondsFrom90k(ticks int64) uint64 {
	if ticks <= 0 {
		return 0
	}
	return uint64(ticks * 1000 / videoClock)
}

func ScaleClockTo90k(ticks int64, clockRate int64) int64 {
	if clockRate <= 0 {
		return ticks
	}
	return ticks * videoClock / clockRate
}
