package nodeagent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type followed struct {
	lines   chan string
	skipped atomic.Int32
	done    chan error
	cancel  context.CancelFunc
}

func follow(t *testing.T, f *Follower) *followed {
	t.Helper()
	f.Poll = 5 * time.Millisecond
	fl := &followed{lines: make(chan string, 100), done: make(chan error, 1)}
	f.Skipped = func() { fl.skipped.Add(1) }
	ctx, cancel := context.WithCancel(context.Background())
	fl.cancel = cancel
	go func() { fl.done <- f.Run(ctx, func(line []byte) { fl.lines <- string(line) }) }()
	t.Cleanup(func() {
		cancel()
		if err := <-fl.done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return fl
}

func (fl *followed) expect(t *testing.T, want ...string) {
	t.Helper()
	for _, w := range want {
		select {
		case got := <-fl.lines:
			if got != w {
				t.Fatalf("line = %q, want %q", got, w)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %q", w)
		}
	}
}

func (fl *followed) expectNone(t *testing.T) {
	t.Helper()
	select {
	case got := <-fl.lines:
		t.Fatalf("unexpected line %q", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func appendTo(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

// waitForOpen gives the follower time to open the file and seek to its end.
func waitForOpen() { time.Sleep(50 * time.Millisecond) }

func TestFollowerReadsAppendedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tetragon.log")
	appendTo(t, path, "old line\n")
	fl := follow(t, &Follower{Path: path})
	waitForOpen()

	appendTo(t, path, "first\nsec")
	fl.expect(t, "first")
	fl.expectNone(t)
	appendTo(t, path, "ond\n\nthird\n")
	fl.expect(t, "second", "third")
}

func TestFollowerFromStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tetragon.log")
	appendTo(t, path, "old line\n")
	fl := follow(t, &Follower{Path: path, FromStart: true})
	fl.expect(t, "old line")
}

func TestFollowerWaitsForTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tetragon.log")
	fl := follow(t, &Follower{Path: path})
	waitForOpen()
	appendTo(t, path, "created later\n")
	fl.expect(t, "created later")
}

func TestFollowerHandlesTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tetragon.log")
	appendTo(t, path, "")
	fl := follow(t, &Follower{Path: path})
	waitForOpen()
	appendTo(t, path, "before truncation, a longer line\n")
	fl.expect(t, "before truncation, a longer line")

	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	waitForOpen()
	appendTo(t, path, "after\n")
	fl.expect(t, "after")
}

func TestFollowerHandlesRotation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("open files cannot be renamed on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "tetragon.log")
	appendTo(t, path, "")
	fl := follow(t, &Follower{Path: path})
	waitForOpen()
	appendTo(t, path, "one\n")
	fl.expect(t, "one")

	// Rotate the way the export does: rename the file and create a new one.
	appendTo(t, path, "written before rotation\n")
	if err := os.Rename(path, filepath.Join(dir, "tetragon-2026-12-19T10-00-00.log")); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, "new file\n")
	fl.expect(t, "written before rotation", "new file")
}

func TestFollowerSkipsLongLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tetragon.log")
	appendTo(t, path, "")
	fl := follow(t, &Follower{Path: path, MaxLine: 16})
	waitForOpen()
	appendTo(t, path, strings.Repeat("x", 40)+"\nshort\n"+strings.Repeat("y", 10))
	fl.expect(t, "short")
	appendTo(t, path, strings.Repeat("y", 10)+"\nend\n")
	fl.expect(t, "end")
	if n := fl.skipped.Load(); n != 2 {
		t.Errorf("skipped %d lines, want 2", n)
	}
}
