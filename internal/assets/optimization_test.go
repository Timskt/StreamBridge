//go:build !lite && !liteweb

package assets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestOptimizationIndexOutsideMediaQuota(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	catalog, err := FromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	if err := os.WriteFile(filepath.Join(dir, optimizationIndex), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range MaxEntries - 1 {
		name := fmt.Sprintf("item-%03d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	usage, _ := catalog.OptimizedUsage(t.Context())
	if !usage.Complete || usage.Entries != MaxEntries-1 || usage.Bytes != MaxEntries-1 {
		t.Fatal("the catalog counted its own private index")
	}
	media := []PortableMedia{{Name: "last.png", Size: 1}, {Name: "extra.png", Size: 1}}
	plans, err := catalog.PlanPortableMedia(t.Context(), media[:1], nil)
	if err != nil || len(plans) != 1 || plans[0].Status != "add" {
		t.Fatal("private index consumed the last available media slot", err)
	}
	if _, err := catalog.PlanPortableMedia(t.Context(), media, nil); !errors.Is(err, ErrQuota) {
		t.Fatal("import beyond the advertised media limit was allowed", err)
	}
}
