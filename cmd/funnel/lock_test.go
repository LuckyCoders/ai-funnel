package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateFileLockExcludesAnotherWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.lock")
	open := func() *os.File {
		t.Helper()
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	first, second := open(), open()
	if err := lockStateFile(first); err != nil {
		t.Fatal(err)
	}
	if err := lockStateFile(second); err == nil {
		t.Fatal("second writer acquired locked state")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lockStateFile(second); err != nil {
		t.Fatalf("closing owner did not release lock: %v", err)
	}
}
