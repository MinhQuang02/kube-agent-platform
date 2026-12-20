package sidecar

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The tables below are in the format of a little-endian host.
const tcpTable = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:3AAE 00000000:0000 0A 00000000:00000000 00:00000000 00000000 15337        0 1001 1 0000000000000000 100 0 0 10 0
   1: 0100007F:3A99 0100007F:C350 01 00000000:00000000 00:00000000 00000000 15337        0 1002 1 0000000000000000 20 4 30 10 -1
   2: 1B00F40A:A0C8 0A00600A:01BB 01 00000000:00000000 00:00000000 00000000 15337        0 2001 1 0000000000000000 20 4 30 10 -1
   3: 1B00F40A:A0CA 0A00600A:01BB 06 00000000:00000000 00:00000000 00000000 15337        0 0 1 0000000000000000 20 4 30 10 -1
   4: 1B00F40A:B000 0A00600A:0050 01 00000000:00000000 00:00000000 00000000 65532        0 3001 1 0000000000000000 20 4 30 10 -1
`

const udp6Table = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  0: 00000000000000000000000001000000:9C40 00000000000000000000000001000000:0035 01 00000000:00000000 00:00000000 00000000 15337        0 2002 2 0000000000000000 0
`

func procNet(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"tcp": tcpTable, "udp6": udp6Table, "udp": "  sl  local_address rem_address\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func littleEndian(t *testing.T) {
	t.Helper()
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("the test tables are in the format of a little-endian host")
	}
}

func ownedBySidecar() (map[uint64]bool, error) {
	// The listener and the loopback connection are the sidecar's.
	return map[uint64]bool{1001: true, 1002: true}, nil
}

func TestBypassScan(t *testing.T) {
	littleEndian(t)
	d := &BypassDetector{UID: 15337, ProcNet: procNet(t), Owned: ownedBySidecar}
	got, err := d.Scan()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tcp 10.244.0.27:41160 -> 10.96.0.10:443 ESTABLISHED", "udp6 [::1]:40000 -> [::1]:53 "}
	if len(got) != len(want) {
		t.Fatalf("found %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("socket %d = %q, want %q", i, got[i], want[i])
		}
	}

	// Sockets of other users, sockets in TIME_WAIT and the sidecar's own
	// sockets are not reported.
	d.UID = 1
	if got, _ := d.Scan(); len(got) != 0 {
		t.Errorf("found %v for another user", got)
	}

	if _, err := (&BypassDetector{UID: 15337, ProcNet: t.TempDir()}).Scan(); err == nil {
		t.Error("a directory without socket tables was accepted")
	}
}

func TestBypassRunReportsConfirmedSocketsOnce(t *testing.T) {
	littleEndian(t)
	var mu sync.Mutex
	var reports [][]Socket
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &BypassDetector{
		UID: 15337, ProcNet: procNet(t), Owned: ownedBySidecar, Interval: 10 * time.Millisecond,
		Detected: func(_ context.Context, s []Socket) {
			mu.Lock()
			defer mu.Unlock()
			reports = append(reports, s)
		},
	}
	done := make(chan struct{})
	go func() { d.Run(ctx); close(done) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 1 || len(reports[0]) != 2 {
		t.Errorf("reports = %v, want one report of two sockets", reports)
	}
}

func TestBypassRunWithoutTables(t *testing.T) {
	d := &BypassDetector{UID: 15337, ProcNet: t.TempDir(), Detected: func(context.Context, []Socket) { t.Error("reported") }}
	done := make(chan struct{})
	go func() { d.Run(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return without socket tables")
	}
}

func TestParseSocketAddr(t *testing.T) {
	littleEndian(t)
	for in, want := range map[string]string{
		"0100007F:1F90":                         "127.0.0.1:8080",
		"00000000000000000000000001000000:0050": "[::1]:80",
		"0000000000000000FFFF00000100007F:0035": "127.0.0.1:53",
	} {
		got, err := parseSocketAddr(in)
		if err != nil || got.String() != want {
			t.Errorf("parseSocketAddr(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0100007F", "zz:0050", "0100007F:zz", "01007F:0050"} {
		if _, err := parseSocketAddr(in); err == nil {
			t.Errorf("parseSocketAddr(%q) succeeded", in)
		}
	}
}

func TestOwnSockets(t *testing.T) {
	dir := t.TempDir()
	links := map[string]string{"3": "socket:[4242]", "4": "pipe:[17]", "5": "/dev/null", "6": "socket:[x]"}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("symbolic links are unavailable: %v", err)
		}
	}
	own, err := ownSockets(dir)
	if err != nil || len(own) != 1 || !own[4242] {
		t.Errorf("own sockets = %v, %v", own, err)
	}
}
