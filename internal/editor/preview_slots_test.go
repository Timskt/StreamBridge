package editor

import "testing"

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
