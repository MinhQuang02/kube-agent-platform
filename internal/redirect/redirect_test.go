package redirect

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func testConfig() *Config {
	return &Config{
		ProxyUID:             15337,
		OutboundPort:         15001,
		InboundPort:          15006,
		ExcludeInboundPorts:  []int{15020, 9090, 15020},
		ExcludeOutboundPorts: []int{53},
		ExcludeOutboundCIDRs: []netip.Prefix{netip.MustParsePrefix("169.254.169.254/32"), netip.MustParsePrefix("fd00::1/8")},
	}
}

func TestRules(t *testing.T) {
	v4 := Rules(testConfig(), false)
	for _, want := range []string{
		"-A KAP_OUTPUT -m owner --uid-owner 15337 -j RETURN",
		"-A KAP_OUTPUT -o lo -j RETURN",
		"-A KAP_OUTPUT -d 169.254.169.254/32 -j RETURN",
		"-A KAP_OUTPUT -p tcp --dport 53 -j RETURN",
		"-A KAP_REDIRECT -p tcp -j REDIRECT --to-ports 15001",
		"-A KAP_INBOUND -p tcp --dport 9090 -j RETURN",
		"-A KAP_INBOUND_REDIRECT -p tcp -j REDIRECT --to-ports 15006",
	} {
		if !strings.Contains(v4, want+"\n") {
			t.Errorf("IPv4 rules lack %q:\n%s", want, v4)
		}
	}
	if strings.Count(v4, "--dport 15020") != 1 {
		t.Error("duplicate excluded ports are not merged")
	}
	if strings.Contains(v4, "fd00::") {
		t.Error("IPv6 network in IPv4 rules")
	}
	// The sidecar's own traffic must be exempted before anything is redirected.
	if strings.Index(v4, "--uid-owner") > strings.Index(v4, "-A KAP_OUTPUT -j KAP_REDIRECT") {
		t.Error("sidecar exemption follows the redirect")
	}
	if !strings.HasPrefix(v4, "*nat\n") || !strings.HasSuffix(v4, "COMMIT\n") {
		t.Error("rules are not a complete nat table")
	}

	v6 := Rules(testConfig(), true)
	if !strings.Contains(v6, "-A KAP_OUTPUT -d fd00::/8 -j RETURN") || strings.Contains(v6, "169.254") {
		t.Errorf("IPv6 rules:\n%s", v6)
	}

	c := testConfig()
	c.InboundPort = 0
	if strings.Contains(Rules(c, false), "PREROUTING -p tcp") {
		t.Error("inbound redirection without an inbound port")
	}
}

func TestValidate(t *testing.T) {
	if err := testConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.ProxyUID = 0 },
		func(c *Config) { c.OutboundPort = 0 },
		func(c *Config) { c.InboundPort = 70000 },
		func(c *Config) { c.ExcludeOutboundPorts = []int{-1} },
	} {
		c := testConfig()
		mutate(c)
		if c.Validate() == nil {
			t.Errorf("invalid configuration accepted: %+v", c)
		}
	}
}

type recorder struct {
	calls []string
	fail  map[string]bool
}

func (r *recorder) run(name, stdin string) error {
	r.calls = append(r.calls, name)
	if !strings.HasPrefix(stdin, "*nat") {
		return errors.New("unexpected input")
	}
	if r.fail[name] {
		return errors.New("not supported")
	}
	return nil
}

func TestRunnerFallsBackToLegacy(t *testing.T) {
	rec := &recorder{fail: map[string]bool{"iptables-nft-restore": true}}
	r := &Runner{Run: rec.run, HasIPv6: func() bool { return false }}
	if err := r.Apply(testConfig()); err != nil {
		t.Fatal(err)
	}
	want := []string{"iptables-nft-restore", "iptables-legacy-restore", "ip6tables-legacy-restore"}
	if strings.Join(rec.calls, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v", rec.calls)
	}
}

func TestRunnerIPv6Failure(t *testing.T) {
	rec := &recorder{fail: map[string]bool{"ip6tables-nft-restore": true}}
	if err := (&Runner{Run: rec.run, HasIPv6: func() bool { return false }}).Apply(testConfig()); err != nil {
		t.Errorf("IPv6 failure without IPv6 addresses: %v", err)
	}
	rec = &recorder{fail: map[string]bool{"ip6tables-nft-restore": true}}
	if err := (&Runner{Run: rec.run, HasIPv6: func() bool { return true }}).Apply(testConfig()); err == nil {
		t.Error("IPv6 failure with an IPv6 address was ignored")
	}
}

func TestRunnerFailsWithoutBackend(t *testing.T) {
	rec := &recorder{fail: map[string]bool{"iptables-nft-restore": true, "iptables-legacy-restore": true}}
	if err := (&Runner{Run: rec.run}).Apply(testConfig()); err == nil {
		t.Error("Apply() succeeded without a working backend")
	}
	rec = &recorder{fail: map[string]bool{"iptables-nft-restore": true}}
	if err := (&Runner{Mode: ModeNFT, Run: rec.run}).Apply(testConfig()); err == nil || len(rec.calls) != 1 {
		t.Errorf("explicit mode fell back: %v, calls %v", err, rec.calls)
	}
}

func TestParse(t *testing.T) {
	ports, err := ParsePorts(" 80, 443 ,,")
	if err != nil || len(ports) != 2 || ports[1] != 443 {
		t.Errorf("ParsePorts() = %v, %v", ports, err)
	}
	if _, err := ParsePorts("80,http"); err == nil {
		t.Error("invalid port accepted")
	}
	cidrs, err := ParseCIDRs("10.0.0.0/8, fd00::/8")
	if err != nil || len(cidrs) != 2 {
		t.Errorf("ParseCIDRs() = %v, %v", cidrs, err)
	}
	if _, err := ParseCIDRs("10.0.0.0"); err == nil {
		t.Error("address without prefix length accepted")
	}
}
