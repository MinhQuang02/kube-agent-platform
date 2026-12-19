//go:build !linux

package egress

import (
	"errors"
	"net"
	"net/netip"
)

// OriginalDestination is only supported on Linux, where connections are
// redirected with iptables.
func OriginalDestination(*net.TCPConn) (netip.AddrPort, error) {
	return netip.AddrPort{}, errors.ErrUnsupported
}
