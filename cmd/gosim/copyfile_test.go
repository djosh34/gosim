package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestCopyFileIfChangedReplacesARunningBinary is djosh34/tigerstore#1009:
// build-tests wrote a test binary over the prepared one in place, which
// fails with "text file busy" while a process still runs it, as the child
// of a metatest whose parent ended before it. The rebuild failed, and so
// did a `go test -count=1` that rebuilds first, with a bare FAIL. The new
// binary replaces the old one, and the process that runs it goes on.
func TestCopyFileIfChangedReplacesARunningBinary(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("text file busy is Linux's")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "prepared.test")
	if err := copyFile(sleep, dst, 0o755); err != nil {
		t.Fatal(err)
	}
	running := exec.Command(dst, "60")
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = running.Process.Kill()
		_ = running.Wait()
	})
	src := filepath.Join(dir, "new.test")
	if err := os.WriteFile(src, []byte("a newer test binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyFileIfChanged(src, dst, 0o755); err != nil {
		t.Fatalf("replace a binary a process still runs: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, []byte("a newer test binary")) {
		t.Fatalf("the prepared binary after the copy: %q, %v", got, err)
	}
	if info, err := os.Stat(dst); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("the prepared binary's mode: %v, %v", info, err)
	}
}
