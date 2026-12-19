// Package redirect installs the iptables rules that redirect a pod's TCP
// traffic to its sidecar.
package redirect

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// Config describes the redirection of a pod.
type Config struct {
	// ProxyUID is the user ID of the sidecar, whose own connections are not
	// redirected.
	ProxyUID int64
	// OutboundPort receives redirected outbound connections.
	OutboundPort int
	// InboundPort receives redirected inbound connections. Zero disables
	// inbound redirection.
	InboundPort int
	// ExcludeInboundPorts are destination ports of inbound connections that
	// reach the pod directly, such as the sidecar's admin port.
	ExcludeInboundPorts []int
	// ExcludeOutboundPorts are destination ports of outbound connections that
	// bypass the sidecar.
	ExcludeOutboundPorts []int
	// ExcludeOutboundCIDRs are destination networks that bypass the sidecar.
	ExcludeOutboundCIDRs []netip.Prefix
}

// Chain names.
const (
	chainInbound         = "KAP_INBOUND"
	chainInboundRedirect = "KAP_INBOUND_REDIRECT"
	chainOutbound        = "KAP_OUTPUT"
	chainRedirect        = "KAP_REDIRECT"
)

// Validate checks the configuration.
func (c *Config) Validate() error {
	var errs []error
	if c.ProxyUID <= 0 {
		errs = append(errs, errors.New("the proxy user ID must be positive"))
	}
	if !validPort(c.OutboundPort) {
		errs = append(errs, fmt.Errorf("invalid outbound port %d", c.OutboundPort))
	}
	if c.InboundPort != 0 && !validPort(c.InboundPort) {
		errs = append(errs, fmt.Errorf("invalid inbound port %d", c.InboundPort))
	}
	for _, p := range slices.Concat(c.ExcludeInboundPorts, c.ExcludeOutboundPorts) {
		if !validPort(p) {
			errs = append(errs, fmt.Errorf("invalid excluded port %d", p))
		}
	}
	return errors.Join(errs...)
}

func validPort(p int) bool { return p > 0 && p < 65536 }

// Rules returns the input of iptables-restore (ipv6 false) or ip6tables-restore
// (ipv6 true) for the nat table.
//
// Outbound TCP connections are redirected to the outbound port, except those of
// the sidecar's user, those on the loopback interface, and excluded
// destinations. Inbound TCP connections are redirected to the inbound port,
// except excluded ports.
func Rules(c *Config, ipv6 bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("*nat")
	for _, chain := range []string{"PREROUTING", "INPUT", "OUTPUT", "POSTROUTING"} {
		line(":%s ACCEPT [0:0]", chain)
	}
	for _, chain := range []string{chainInbound, chainInboundRedirect, chainOutbound, chainRedirect} {
		line(":%s - [0:0]", chain)
	}

	if c.InboundPort != 0 {
		line("-A %s -p tcp -j REDIRECT --to-ports %d", chainInboundRedirect, c.InboundPort)
		line("-A PREROUTING -p tcp -j %s", chainInbound)
		for _, p := range sortedPorts(c.ExcludeInboundPorts) {
			line("-A %s -p tcp --dport %d -j RETURN", chainInbound, p)
		}
		line("-A %s -p tcp -j %s", chainInbound, chainInboundRedirect)
	}

	line("-A %s -p tcp -j REDIRECT --to-ports %d", chainRedirect, c.OutboundPort)
	line("-A OUTPUT -p tcp -j %s", chainOutbound)
	line("-A %s -m owner --uid-owner %d -j RETURN", chainOutbound, c.ProxyUID)
	line("-A %s -o lo -j RETURN", chainOutbound)
	for _, cidr := range c.ExcludeOutboundCIDRs {
		if cidr.Addr().Is6() == ipv6 {
			line("-A %s -d %s -j RETURN", chainOutbound, cidr.Masked())
		}
	}
	for _, p := range sortedPorts(c.ExcludeOutboundPorts) {
		line("-A %s -p tcp --dport %d -j RETURN", chainOutbound, p)
	}
	line("-A %s -j %s", chainOutbound, chainRedirect)
	line("COMMIT")
	return b.String()
}

func sortedPorts(ports []int) []int {
	out := slices.Clone(ports)
	slices.Sort(out)
	return slices.Compact(out)
}

// Mode selects the iptables backend.
type Mode string

// Backends.
const (
	ModeAuto   Mode = "auto"
	ModeNFT    Mode = "nft"
	ModeLegacy Mode = "legacy"
)

// Runner applies rules with iptables-restore.
type Runner struct {
	Mode Mode
	// Run executes a command with the given standard input. Defaults to
	// os/exec.
	Run func(name string, stdin string) error
	// HasIPv6 reports whether the pod has a routable IPv6 address. Defaults to
	// inspecting the network interfaces.
	HasIPv6 func() bool
	// Log receives progress messages.
	Log func(format string, args ...any)
}

// Apply installs the rules for IPv4 and, where possible, IPv6. IPv6 failures
// are fatal only if the pod has a routable IPv6 address, since the rules are
// otherwise not needed and the kernel may lack IPv6 NAT support.
func (r *Runner) Apply(c *Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	run, hasIPv6, logf := r.Run, r.HasIPv6, r.Log
	if run == nil {
		run = execRun
	}
	if hasIPv6 == nil {
		hasIPv6 = podHasIPv6
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}

	modes := []Mode{r.Mode}
	if r.Mode == "" || r.Mode == ModeAuto {
		modes = []Mode{ModeNFT, ModeLegacy}
	}
	var mode Mode
	var errs []error
	for _, m := range modes {
		if err := run("iptables-"+string(m)+"-restore", Rules(c, false)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m, err))
			continue
		}
		mode = m
		break
	}
	if mode == "" {
		return fmt.Errorf("installing IPv4 rules failed: %w", errors.Join(errs...))
	}
	logf("installed IPv4 rules with the %s backend", mode)

	if err := run("ip6tables-"+string(mode)+"-restore", Rules(c, true)); err != nil {
		if hasIPv6() {
			return fmt.Errorf("installing IPv6 rules failed: %w", err)
		}
		logf("skipped IPv6 rules, the pod has no routable IPv6 address: %v", err)
		return nil
	}
	logf("installed IPv6 rules with the %s backend", mode)
	return nil
}

func execRun(name, stdin string) error {
	cmd := exec.Command(name)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

func podHasIPv6() bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		ip := prefix.Addr()
		if ip.Is6() && !ip.Is4In6() && ip.IsGlobalUnicast() {
			return true
		}
	}
	return false
}

// ParsePorts parses a comma-separated list of ports.
func ParsePorts(s string) ([]int, error) {
	var ports []int
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := strconv.Atoi(part)
		if err != nil || !validPort(p) {
			return nil, fmt.Errorf("invalid port %q", part)
		}
		ports = append(ports, p)
	}
	return ports, nil
}

// ParseCIDRs parses a comma-separated list of networks.
func ParseCIDRs(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("invalid network %q", part)
		}
		out = append(out, p)
	}
	return out, nil
}
