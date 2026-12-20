package sidecar

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Socket is a socket of the pod's network namespace.
type Socket struct {
	Protocol string `json:"protocol"`
	Local    string `json:"local"`
	Remote   string `json:"remote,omitempty"`
	State    string `json:"state,omitempty"`

	inode uint64
}

func (s Socket) String() string {
	if s.Remote == "" {
		return fmt.Sprintf("%s %s %s", s.Protocol, s.Local, s.State)
	}
	return fmt.Sprintf("%s %s -> %s %s", s.Protocol, s.Local, s.Remote, s.State)
}

// BypassDetector finds sockets of the sidecar's user that the sidecar does
// not own. The redirection rules exempt the sidecar's user, so such a socket
// belongs to another container of the pod that runs as that user, by its
// image or by changing its user at runtime, and reaches the network around the
// sidecar.
//
// The pod's sockets and their owners are read from /proc/net, which shows the
// network namespace that the pod's containers share, and the sidecar's own
// sockets from its file descriptors. A socket is reported once it was seen in
// two consecutive scans without belonging to the sidecar, so that sockets the
// sidecar closes between the two reads are not reported.
type BypassDetector struct {
	// UID is the sidecar's user ID.
	UID uint32
	// ProcNet holds the tcp, tcp6, udp and udp6 tables. Defaults to /proc/net.
	ProcNet string
	// Owned returns the inodes of the sidecar's sockets. Defaults to reading
	// /proc/self/fd.
	Owned func() (map[uint64]bool, error)
	// Interval between scans. Defaults to two seconds.
	Interval time.Duration
	Logger   *slog.Logger
	// Detected receives the sockets found in a scan, each socket once.
	Detected func(ctx context.Context, sockets []Socket)
}

var socketTables = []string{"tcp", "tcp6", "udp", "udp6"}

// Run scans until ctx is canceled. It returns at once if the socket tables
// cannot be read, as in sandboxes that do not provide them.
func (d *BypassDetector) Run(ctx context.Context) {
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	if _, err := d.Scan(); err != nil {
		log.Warn("detection of traffic around the sidecar is unavailable", "error", err)
		return
	}
	interval := d.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	seen := map[uint64]bool{}
	reported := map[uint64]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		found, err := d.Scan()
		if err != nil {
			log.Error("scanning the pod's sockets failed", "error", err)
			continue
		}
		next := make(map[uint64]bool, len(found))
		var confirmed []Socket
		for _, s := range found {
			next[s.inode] = true
			if seen[s.inode] && !reported[s.inode] {
				reported[s.inode] = true
				confirmed = append(confirmed, s)
			}
		}
		seen = next
		if len(confirmed) > 0 && d.Detected != nil {
			d.Detected(ctx, confirmed)
		}
	}
}

// Scan returns the sockets of the sidecar's user that the sidecar does not
// own.
func (d *BypassDetector) Scan() ([]Socket, error) {
	dir := d.ProcNet
	if dir == "" {
		dir = "/proc/net"
	}
	var candidates []Socket
	read := 0
	for _, table := range socketTables {
		data, err := os.ReadFile(filepath.Join(dir, table))
		if errors.Is(err, fs.ErrNotExist) {
			// Kernels without IPv6 have no tcp6 and udp6 tables.
			continue
		}
		if err != nil {
			return nil, err
		}
		read++
		sockets, err := parseSocketTable(table, data, d.UID)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", table, err)
		}
		candidates = append(candidates, sockets...)
	}
	if read == 0 {
		return nil, fmt.Errorf("no socket table in %s", dir)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	owned := d.Owned
	if owned == nil {
		owned = func() (map[uint64]bool, error) { return ownSockets("/proc/self/fd") }
	}
	own, err := owned()
	if err != nil {
		return nil, err
	}
	var foreign []Socket
	for _, s := range candidates {
		if !own[s.inode] {
			foreign = append(foreign, s)
		}
	}
	return foreign, nil
}

// ownSockets returns the inodes of the sockets among the sidecar's file
// descriptors.
func ownSockets(dir string) (map[uint64]bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	own := make(map[uint64]bool, len(entries))
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			// The descriptor was closed since the directory was read.
			continue
		}
		if v, ok := strings.CutPrefix(target, "socket:["); ok {
			if inode, err := strconv.ParseUint(strings.TrimSuffix(v, "]"), 10, 64); err == nil {
				own[inode] = true
			}
		}
	}
	return own, nil
}

var tcpStates = map[string]string{
	"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV", "04": "FIN_WAIT1", "05": "FIN_WAIT2",
	"06": "TIME_WAIT", "07": "CLOSE", "08": "CLOSE_WAIT", "09": "LAST_ACK", "0A": "LISTEN", "0B": "CLOSING",
}

// parseSocketTable returns the sockets of a /proc/net table that belong to uid
// and have an inode, which sockets in TIME_WAIT no longer have.
func parseSocketTable(table string, data []byte, uid uint32) ([]Socket, error) {
	var out []Socket
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	header := true
	for sc.Scan() {
		if header {
			header = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		owner, err := strconv.ParseUint(f[7], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid uid %q", f[7])
		}
		inode, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid inode %q", f[9])
		}
		if owner != uint64(uid) || inode == 0 {
			continue
		}
		local, err := parseSocketAddr(f[1])
		if err != nil {
			return nil, err
		}
		s := Socket{Protocol: table, Local: local.String(), inode: inode}
		if remote, err := parseSocketAddr(f[2]); err == nil && remote.Port() != 0 {
			s.Remote = remote.String()
		}
		if strings.HasPrefix(table, "tcp") {
			s.State = tcpStates[strings.ToUpper(f[3])]
		}
		out = append(out, s)
	}
	return out, sc.Err()
}

// parseSocketAddr parses an address of a /proc/net table: the IP address in
// hexadecimal, as 32-bit words in host byte order, and the port.
func parseSocketAddr(s string) (netip.AddrPort, error) {
	ipHex, portHex, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, fmt.Errorf("invalid socket address %q", s)
	}
	raw, err := hex.DecodeString(ipHex)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, fmt.Errorf("invalid socket address %q", s)
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("invalid socket address %q", s)
	}
	// The kernel prints each 32-bit word of the address as a number in host
	// byte order; writing the numbers back in that order restores the bytes.
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	addr, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), nil
}
