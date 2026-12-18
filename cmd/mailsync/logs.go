package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
)

// logMax is the size past which mailsync.log is moved to mailsync.log.1 (at start).
const logMax = 5 << 20

// keepLogs writes the log to dataDir/mailsync.log as well as stderr, and a crash's report (a
// panic in any goroutine, a fatal runtime error) to dataDir/crash.log as well. Both outlive the
// container: a release rolled back recreates it, and its own log goes with the old one.
// Failures here are only said: they don't stop mailsync.
func keepLogs(dataDir string) {
	name := filepath.Join(dataDir, "mailsync.log")
	if fi, err := os.Stat(name); err == nil && fi.Size() > logMax {
		if err := os.Rename(name, name+".1"); err != nil {
			log.Printf("log: %v", err)
		}
	}
	if f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err != nil {
		log.Printf("log: %v", err)
	} else {
		log.SetOutput(io.MultiWriter(os.Stderr, f))
	}
	crash, err := os.OpenFile(filepath.Join(dataDir, "crash.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		log.Printf("crash log: %v", err)
		return
	}
	if err := debug.SetCrashOutput(crash, debug.CrashOptions{}); err != nil {
		log.Printf("crash log: %v", err)
	}
	crash.Close() // SetCrashOutput keeps its own copy
}
