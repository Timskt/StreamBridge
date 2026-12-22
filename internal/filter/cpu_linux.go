package filter

import (
	"bytes"
	"os"
	"strconv"
)

func CPUSupported() bool { return true }

func readCPUTimes() cpuTimes {
	file, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTimes{}
	}
	defer file.Close()
	// Just the aggregate CPU line, independent of the host's core count.
	var buf [256]byte
	n, err := file.Read(buf[:])
	if err != nil {
		return cpuTimes{}
	}
	return parseProcStat(buf[:n])
}

func parseProcStat(data []byte) cpuTimes {
	line, _, complete := bytes.Cut(data, []byte{'\n'})
	fields := bytes.Fields(line)
	if !complete || len(fields) < 5 || string(fields[0]) != "cpu" {
		return cpuTimes{}
	}
	// user nice system idle iowait irq softirq steal. Guest and guest_nice
	// are included in user and nice already. Treat I/O wait as idle time.
	var times cpuTimes
	for i := 1; i < min(len(fields), 9); i++ {
		value, err := strconv.ParseUint(string(fields[i]), 10, 64)
		if err != nil || value > ^uint64(0)-times.total {
			return cpuTimes{}
		}
		times.total += value
		if i == 4 || i == 5 {
			times.idle += value
		}
	}
	return times
}
