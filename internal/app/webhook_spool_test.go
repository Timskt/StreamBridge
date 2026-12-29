package app

import (
	"os"
	"testing"
)

func TestWebhookSpoolLock(t *testing.T) {
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	root, lock, err := openWebhookSpool(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	defer lock.Close()
	if _, _, err := openWebhookSpool(path); err == nil {
		t.Fatal("two gateways locked one spool")
	}
}
