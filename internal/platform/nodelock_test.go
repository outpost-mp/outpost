//go:build !windows

package platform

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Two nodes with one data folder would be two live nodes with the same ID.
func TestNodeLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireNodeLock(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireNodeLock(dir, 0); err == nil || !strings.Contains(err.Error(), "already running with "+dir) {
		t.Fatalf("a second node with the same folder: %v", err)
	}
	other, err := AcquireNodeLock(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("another folder: %v", err)
	}
	other()
	// An update starts the new program while the old one is still ending: it waits.
	go func() {
		time.Sleep(200 * time.Millisecond)
		release()
	}()
	again, err := AcquireNodeLock(dir, 20*time.Second)
	if err != nil {
		t.Fatalf("after the first one let go: %v", err)
	}
	again()
	if _, err := AcquireNodeLock(filepath.Join(dir, "missing"), 0); err == nil || strings.Contains(err.Error(), "already running") {
		t.Errorf("a folder that is not there: %v", err)
	}
}
