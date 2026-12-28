package editor

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestPreviewDecoderAccounting(t *testing.T) {
	var slots previewSlots
	release := slots.track(os.Getpid())
	first := slots.snapshot()
	if first.Active != 1 || first.CPUPercent != nil {
		t.Fatalf("first sample %+v", first)
	}
	if (runtime.GOOS == "linux" || runtime.GOOS == "windows") && first.RSSMiB <= 0 {
		t.Fatal("missing resident memory")
	}
	firstDecoder := slots.decoders[os.Getpid()]
	firstDecoder.percent = new(12.25)
	firstDecoder.rss = 45
	second := slots.track(2)
	pair := slots.decoders[2]
	pair.at = time.Now()
	if partial := slots.snapshot(); partial.RSSMiB != 0 || partial.CPUPercent != nil {
		t.Fatalf("partial totals reported: %+v", partial)
	}
	pair.rss, pair.percent = 10, new(1.25)
	total := slots.snapshot()
	if total.Active != 2 || total.CPUPercent == nil || *total.CPUPercent != 13.5 || total.RSSMiB != 55 {
		t.Fatalf("wrong totals %+v", total)
	}
	second()
	release()
	if slots.snapshot() != (decoderStatus{}) {
		t.Fatal("decoder retained after exit")
	}
}

func TestPreviewSlotsPermitOneStreamOrOnePairedCompare(t *testing.T) {
	var slots previewSlots
	regularRelease, ok := slots.acquire("")
	if !ok {
		t.Fatal("first regular preview was rejected")
	}
	if _, ok := slots.acquire(""); ok {
		t.Fatal("second regular preview exceeded the single-stream budget")
	}
	if _, ok := slots.acquire("compare_a"); ok {
		t.Fatal("comparison was admitted while a regular decoder was active")
	}
	regularRelease()

	firstRelease, ok := slots.acquire("compare_a")
	if !ok {
		t.Fatal("first comparison side was rejected")
	}
	secondRelease, ok := slots.acquire("compare_a")
	if !ok {
		t.Fatal("matching comparison side was rejected")
	}
	if _, ok := slots.acquire("compare_a"); ok {
		t.Fatal("comparison exceeded its two-decoder budget")
	}
	if _, ok := slots.acquire("compare_b"); ok {
		t.Fatal("independent comparison exceeded the shared decoder budget")
	}
	if _, ok := slots.acquire(""); ok {
		t.Fatal("regular preview was admitted alongside a comparison")
	}
	firstRelease()
	secondRelease()
	thirdRelease, ok := slots.acquire("")
	if !ok {
		t.Fatal("preview slot was not released after the comparison stopped")
	}
	thirdRelease()
}

func TestPreviewSlotsRejectInvalidComparisonID(t *testing.T) {
	var slots previewSlots
	for _, id := range []string{"bad id", "bad/route", "bad?query", string(make([]byte, 65))} {
		if _, ok := slots.acquire(id); ok {
			t.Fatalf("invalid comparison ID %q was accepted", id)
		}
	}
}
