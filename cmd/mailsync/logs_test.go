package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A panic in another goroutine, as a library's reader would, lands in crash.log.
func TestCrashLog(t *testing.T) {
	if dir := os.Getenv("MAILSYNC_CRASH_DIR"); dir != "" {
		keepLogs(dir)
		done := make(chan bool)
		go func() { var m map[string]int; m["x"] = 1; done <- true }()
		<-done
		return
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashLog$")
	cmd.Env = append(os.Environ(), "MAILSYNC_CRASH_DIR="+dir)
	if err := cmd.Run(); err == nil {
		t.Fatal("the child didn't crash")
	}
	b, err := os.ReadFile(filepath.Join(dir, "crash.log"))
	if err != nil || !strings.Contains(string(b), "assignment to entry in nil map") || !strings.Contains(string(b), "goroutine") {
		t.Fatalf("crash.log: %v\n%s", err, b)
	}
}
