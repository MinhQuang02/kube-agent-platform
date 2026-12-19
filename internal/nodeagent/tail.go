package nodeagent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"time"
)

// Defaults of Follower.
const (
	DefaultPollInterval = 250 * time.Millisecond
	DefaultMaxLine      = 1 << 20
)

// Follower reads the lines appended to a file. It follows the file when it is
// rotated, by renaming it and creating a new file at the path or by
// truncating it, and waits for the file if it does not exist.
type Follower struct {
	Path string
	// FromStart reads the file that exists at startup from its beginning
	// rather than from its end. Files created later are always read from
	// their beginning.
	FromStart bool
	// Poll is how often the file is checked for new lines and rotation.
	Poll time.Duration
	// MaxLine is the longest line passed on; longer lines are skipped.
	MaxLine int
	// Skipped is called for every line that is longer than MaxLine.
	Skipped func()
}

// Run passes complete lines, without their line break, to handle until ctx is
// done. handle must not retain the line.
func (f *Follower) Run(ctx context.Context, handle func(line []byte)) error {
	poll, maxLine := f.Poll, f.MaxLine
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	if maxLine <= 0 {
		maxLine = DefaultMaxLine
	}
	wait := func() bool {
		t := time.NewTimer(poll)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}

	file, err := f.open(ctx, f.FromStart, wait)
	if err != nil || file == nil {
		return err
	}
	defer func() { _ = file.Close() }()

	r := &lineReader{maxLine: maxLine, handle: handle, skipped: f.Skipped}
	buf := make([]byte, 64<<10)
	var offset int64
	draining := false
	for {
		n, err := file.Read(buf)
		if n > 0 {
			offset += int64(n)
			r.feed(buf[:n])
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if draining {
			// The rotated file is read to its end; continue with the new one.
			_ = file.Close()
			if file, err = f.open(ctx, true, wait); err != nil || file == nil {
				return err
			}
			r.reset()
			offset, draining = 0, false
			continue
		}
		switch rotated, truncated := f.check(file, offset); {
		case rotated:
			// Lines written before the rotation may still be unread.
			draining = true
			continue
		case truncated:
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			r.reset()
			offset = 0
			continue
		}
		if !wait() {
			return nil
		}
	}
}

// open opens the file, waiting until it exists. It returns nil when ctx is
// done.
func (f *Follower) open(ctx context.Context, fromStart bool, wait func() bool) (*os.File, error) {
	for {
		file, err := os.Open(f.Path)
		if err == nil {
			if !fromStart {
				if _, err := file.Seek(0, io.SeekEnd); err != nil {
					_ = file.Close()
					return nil, err
				}
			}
			return file, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		// A file created while waiting is read from its beginning.
		fromStart = true
		if ctx.Err() != nil || !wait() {
			return nil, nil //nolint:nilerr // The file is awaited until ctx is done.
		}
	}
}

// check reports whether the path now names another file, or whether the open
// file was truncated below the read offset.
func (f *Follower) check(file *os.File, offset int64) (rotated, truncated bool) {
	current, err := file.Stat()
	if err != nil {
		return true, false
	}
	named, err := os.Stat(f.Path)
	if err == nil && !os.SameFile(current, named) {
		return true, false
	}
	return false, current.Size() < offset
}

// lineReader splits a stream into lines.
type lineReader struct {
	maxLine    int
	handle     func([]byte)
	skipped    func()
	pending    []byte
	discarding bool
}

func (r *lineReader) feed(data []byte) {
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			r.keep(data)
			return
		}
		if r.discarding {
			r.discarding = false
		} else {
			line := data[:i]
			if len(r.pending) > 0 {
				r.pending = append(r.pending, line...)
				line = r.pending
			}
			if len(line) > r.maxLine {
				r.skip()
			} else if len(line) > 0 {
				r.handle(line)
			}
		}
		r.pending = r.pending[:0]
		data = data[i+1:]
	}
}

// keep holds the start of an incomplete line.
func (r *lineReader) keep(data []byte) {
	if r.discarding {
		return
	}
	if len(r.pending)+len(data) > r.maxLine {
		r.pending = r.pending[:0]
		r.discarding = true
		r.skip()
		return
	}
	r.pending = append(r.pending, data...)
}

func (r *lineReader) skip() {
	if r.skipped != nil {
		r.skipped()
	}
}

// reset drops an incomplete line, which ends a file that was rotated or
// truncated.
func (r *lineReader) reset() {
	r.pending = r.pending[:0]
	r.discarding = false
}
