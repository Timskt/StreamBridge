package media

import "testing"

func TestNormalizePTSWrap(t *testing.T) {
	before := int64(uint64(0xffffffff) - 9000)
	after := NormalizePTS(before, 1000)
	if after <= before {
		t.Fatalf("timestamp did not advance across wrap: before=%d after=%d", before, after)
	}
}

func TestMillisecondsFrom90k(t *testing.T) {
	if got := MillisecondsFrom90k(90000); got != 1000 {
		t.Fatalf("got %d ms", got)
	}
}
