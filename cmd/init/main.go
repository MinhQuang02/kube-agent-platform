// Command init installs the iptables rules that redirect a pod's TCP traffic
// to the Kube Agent Platform sidecar and reject traffic that would bypass it.
// It runs as an init container.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/MinhQuang02/kube-agent-platform/internal/redirect"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		c                                     redirect.Config
		inboundExclusions, outboundExclusions string
		cidrExclusions, mode, resolvConf      string
		dryRun, showVersion                   bool
	)
	flag.Int64Var(&c.ProxyUID, "proxy-uid", 15337, "User ID of the sidecar, whose connections are not redirected.")
	flag.IntVar(&c.OutboundPort, "outbound-port", 15001, "Port that receives redirected outbound connections.")
	flag.IntVar(&c.InboundPort, "inbound-port", 15006, "Port that receives redirected inbound connections; 0 disables inbound redirection.")
	flag.StringVar(&inboundExclusions, "exclude-inbound-ports", "15020", "Comma-separated inbound ports that are not redirected.")
	flag.StringVar(&outboundExclusions, "exclude-outbound-ports", "", "Comma-separated outbound ports that are not redirected.")
	flag.StringVar(&cidrExclusions, "exclude-outbound-cidrs", "", "Comma-separated destination networks that are not redirected.")
	flag.StringVar(&resolvConf, "resolv-conf", "/etc/resolv.conf",
		"File that lists the pod's nameservers, which it reaches directly for DNS. Empty allows no DNS server.")
	flag.StringVar(&mode, "mode", string(redirect.ModeAuto), "iptables backend: auto, nft or legacy.")
	flag.BoolVar(&dryRun, "dry-run", false, "Print the rules instead of installing them.")
	flag.BoolVar(&showVersion, "version", false, "Print the version and exit.")
	flag.Parse()

	if showVersion {
		fmt.Println(version.String())
		return nil
	}
	var err error
	if c.ExcludeInboundPorts, err = redirect.ParsePorts(inboundExclusions); err != nil {
		return err
	}
	if c.ExcludeOutboundPorts, err = redirect.ParsePorts(outboundExclusions); err != nil {
		return err
	}
	if c.ExcludeOutboundCIDRs, err = redirect.ParseCIDRs(cidrExclusions); err != nil {
		return err
	}
	if resolvConf != "" {
		data, err := os.ReadFile(resolvConf)
		if err != nil {
			return fmt.Errorf("reading the nameservers: %w", err)
		}
		c.Nameservers = redirect.ParseResolvConf(string(data))
	}
	if err := c.Validate(); err != nil {
		return err
	}
	if dryRun {
		fmt.Print(redirect.Rules(&c, false))
		return nil
	}
	switch redirect.Mode(mode) {
	case redirect.ModeAuto, redirect.ModeNFT, redirect.ModeLegacy:
	default:
		return fmt.Errorf("invalid mode %q", mode)
	}
	r := &redirect.Runner{
		Mode: redirect.Mode(mode),
		Log:  func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	}
	return r.Apply(&c)
}
