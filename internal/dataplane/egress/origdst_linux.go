//go:build linux

package egress

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

// OriginalDestination returns the destination a connection had before it was
// redirected to the proxy by an iptables REDIRECT rule.
func OriginalDestination(c *net.TCPConn) (netip.AddrPort, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return netip.AddrPort{}, err
	}
	var dst netip.AddrPort
	var sockErr error
	ctrlErr := raw.Control(func(fd uintptr) {
		local, _ := netip.ParseAddrPort(c.LocalAddr().String())
		if local.Addr().Unmap().Is4() {
			mreq, err := unix.GetsockoptIPv6Mreq(int(fd), unix.SOL_IP, unix.SO_ORIGINAL_DST)
			if err != nil {
				sockErr = err
				return
			}
			// The kernel returns a struct sockaddr_in: family, port, address.
			port := binary.BigEndian.Uint16(mreq.Multiaddr[2:4])
			dst = netip.AddrPortFrom(netip.AddrFrom4([4]byte(mreq.Multiaddr[4:8])), port)
			return
		}
		info, err := unix.GetsockoptIPv6MTUInfo(int(fd), unix.SOL_IPV6, unix.SO_ORIGINAL_DST)
		if err != nil {
			sockErr = err
			return
		}
		var b [2]byte
		binary.NativeEndian.PutUint16(b[:], info.Addr.Port)
		dst = netip.AddrPortFrom(netip.AddrFrom16(info.Addr.Addr), binary.BigEndian.Uint16(b[:]))
	})
	if ctrlErr != nil {
		return netip.AddrPort{}, ctrlErr
	}
	if sockErr != nil {
		return netip.AddrPort{}, fmt.Errorf("reading original destination: %w", sockErr)
	}
	return dst, nil
}
