package gb28181

import (
	"testing"
)

func TestPortAllocator(t *testing.T) {
	allocator := NewPortAllocator(30000, 30001)
	first, err := allocator.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	second, err := allocator.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("allocated the same RTP port twice")
	}
	if _, err := allocator.Allocate(); err == nil {
		t.Fatal("expected allocator exhaustion")
	}
	allocator.Release(first)
	if _, err := allocator.Allocate(); err != nil {
		t.Fatal(err)
	}
}
