package memlimit

import (
	"math"
	"runtime/debug"
	"testing"
	"testing/fstest"
)

func TestRead(t *testing.T) {
	const v2, v1 = "sys/fs/cgroup/memory.max", "sys/fs/cgroup/memory/memory.limit_in_bytes"
	for _, tt := range []struct {
		name, file, content string
		want                int64
	}{
		{name: "limit of control groups v2", file: v2, content: "268435400\n", want: 241591860},
		{name: "no limit in control groups v2", file: v2, content: "max\n"},
		{name: "limit of control groups v1", file: v1, content: "268435400\n", want: 241591860},
		{name: "no limit in control groups v1", file: v1, content: "9223372036854771712\n"},
		{name: "unexpected content", file: v2, content: "\n"},
		{name: "no control groups", file: "etc/hostname", content: "host"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := read(fstest.MapFS{tt.file: {Data: []byte(tt.content)}}); got != tt.want {
				t.Errorf("read() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSetKeepsTheConfiguredLimit(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "100MiB")
	before := debug.SetMemoryLimit(-1)
	if got := Set(); got != 0 {
		t.Errorf("Set() = %d, want 0", got)
	}
	if after := debug.SetMemoryLimit(-1); after != before || after != math.MaxInt64 {
		t.Errorf("the memory limit changed from %d to %d", before, after)
	}
}
