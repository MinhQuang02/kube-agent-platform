// Package version exposes build information injected at link time.
package version

import (
	"fmt"
	"runtime"
)

// Build information, set with -ldflags "-X <package>.Version=..." at build time.
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)

// String returns a human-readable description of the build.
func String() string {
	return fmt.Sprintf("%s (commit %s, built %s, %s)", Version, Commit, Date, runtime.Version())
}
