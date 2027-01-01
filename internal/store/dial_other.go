//go:build !linux

package store

import "syscall"

func limitUnacknowledged(string, string, syscall.RawConn) error { return nil }
