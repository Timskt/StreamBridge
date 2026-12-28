package app

// Windows IP Helper uses a count followed by fixed-width owner-PID rows.
func countOwnerRows(data []uint32, words int, pid uint32) (int, bool) {
	if words < 1 || len(data) == 0 || uint64(data[0]) > uint64((len(data)-1)/words) {
		return 0, false
	}
	count := 0
	for i := 1; i <= int(data[0]); i++ {
		if data[i*words] == pid {
			count++
		}
	}
	return count, true
}
