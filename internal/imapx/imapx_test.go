package imapx

import (
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func TestConnLost(t *testing.T) {
	lost := []error{
		fmt.Errorf("home: fetch: %w", &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeLimit, Text: "Too many requests"}),
		fmt.Errorf("home: append: %w", &net.OpError{Op: "write", Net: "tcp", Err: net.ErrClosed}),
		fmt.Errorf("x: %w", io.EOF),
		&imap.Error{Type: imap.StatusResponseTypeBye},
	}
	for _, err := range lost {
		if !ConnLost(err) {
			t.Errorf("not taken for lost: %v", err)
		}
	}
	kept := []error{
		fmt.Errorf("home: select: %w", &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeNonExistent}),
		fmt.Errorf("home: fetch: no such message"),
	}
	for _, err := range kept {
		if ConnLost(err) {
			t.Errorf("taken for lost: %v", err)
		}
	}
}

func TestPacing(t *testing.T) {
	x := &Conn{gap: time.Minute / 6000} // 10ms
	start := time.Now()
	for range 11 {
		x.cmd()
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("11 paced commands at 10ms took %v, want about 100ms", d)
	}
	y := &Conn{} // unpaced
	start = time.Now()
	for range 1000 {
		y.cmd()
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("unpaced took %v", d)
	}
}
