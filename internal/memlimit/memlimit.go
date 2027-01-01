// Package memlimit tells the garbage collector about the memory limit of the
// container. Without it, a process under load grows beyond the limit and is killed,
// although most of its memory is garbage.
package memlimit

import (
	"io/fs"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// files contain the memory limit of the container, in control groups v2 and v1.
var files = []string{"sys/fs/cgroup/memory.max", "sys/fs/cgroup/memory/memory.limit_in_bytes"}

// percent is the part of the limit that the Go runtime may use. The rest is for
// memory that the runtime does not manage.
const percent = 90

// unlimited is the least value that control groups v1 report without a limit, which
// depends on the page size.
const unlimited = math.MaxInt64 / 2

// Set sets the memory limit of the Go runtime from that of the container, and returns
// it. It returns 0 if the container has no limit, or if GOMEMLIMIT is set.
func Set() int64 {
	if os.Getenv("GOMEMLIMIT") != "" {
		return 0
	}
	limit := read(os.DirFS("/"))
	if limit > 0 {
		debug.SetMemoryLimit(limit)
	}
	return limit
}

func read(root fs.FS) int64 {
	for _, name := range files {
		data, err := fs.ReadFile(root, name)
		if err != nil {
			continue
		}
		// The value is "max" without a limit.
		limit, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		if err != nil || limit <= 0 || limit >= unlimited {
			return 0
		}
		return limit / 100 * percent
	}
	return 0
}
