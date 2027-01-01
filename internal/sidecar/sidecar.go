// Package sidecar assembles the data plane of a governed pod: the explicit
// model and tool proxy, the transparent outbound and inbound listeners, the
// configuration source and the admin endpoints.
package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/intercept"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

// Default listen addresses. The explicit proxy and the outbound listener bind
// to the loopback interface, so only containers of the pod can use them.
const (
	DefaultProxyAddr    = "127.0.0.1:15000"
	DefaultOutboundAddr = "127.0.0.1:15001"
	DefaultInboundAddr  = ":15006"
	DefaultAdminAddr    = ":15020"
)

// Options configure the sidecar.
type Options struct {
	Identity proxy.Identity

	// ProxyAddr is the address of the explicit model and tool proxy.
	ProxyAddr string
	// OutboundAddr receives redirected outbound connections. Empty disables it.
	OutboundAddr string
	// InboundAddr receives redirected inbound connections. Empty disables it.
	InboundAddr string
	// AdminAddr serves health and status endpoints.
	AdminAddr string

	// Source delivers configuration bundles.
	Source Source
	// RunIdleTimeout ends runs that have made no request for this long.
	RunIdleTimeout time.Duration

	Logger *slog.Logger
	// Sink receives step events. Defaults to logging them.
	Sink event.Sink
	// StepBuffer describes the steps that wait for their delivery to the server, if
	// Sink sends them there.
	StepBuffer interface {
		Buffered() int
		Dropped() uint64
	}
	// Budgets enforces AgentBudgets with leases from the server. Without it,
	// model calls of agents with enforced budgets are denied.
	Budgets *budget.Manager
	// IdentityTokens obtains identity tokens for tool servers and other agents
	// from the server. Without it, calls to other agents and requests to tool
	// servers that receive identity tokens fail.
	IdentityTokens proxy.IdentityTokens
	// Callers verifies the identity tokens of calling agents. Without it, their
	// calls are rejected.
	Callers proxy.CallerVerifier
	// Users verifies and exchanges the tokens of the agent's users. Defaults to a
	// client of their identity provider.
	Users proxy.UserTokens
	// Probes are the HTTP probes of the pod's containers.
	Probes []proxy.Probe
	// Approvals obtains approvals of held tool calls from the server.
	// Without it, tool calls that require approval are denied.
	Approvals proxy.Approvals
	// Tasks obtains the task of the pod from the server. Without it, Task agents
	// cannot read their task from the sidecar.
	Tasks proxy.Tasks
}

// Source delivers configuration bundles to the sidecar. Run calls apply with
// every new bundle until ctx is canceled.
type Source interface {
	Run(ctx context.Context, apply func(*config.Bundle) error)
}

// Sidecar is a running data plane.
type Sidecar struct {
	opts     Options
	proxy    *proxy.Proxy
	compiler *policy.Compiler
	log      *slog.Logger

	servers []server

	mu        sync.Mutex
	lastError string
}

// New prepares a sidecar.
func New(o Options) (*Sidecar, error) {
	if o.Source == nil {
		return nil, errors.New("a configuration source is required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Sink == nil {
		o.Sink = event.LogSink{Logger: o.Logger}
	}
	if o.RunIdleTimeout <= 0 {
		o.RunIdleTimeout = 15 * time.Minute
	}
	if o.Users == nil {
		o.Users = oidc.NewClient(nil)
	}
	compiler, err := policy.NewCompiler()
	if err != nil {
		return nil, err
	}
	return &Sidecar{
		opts:     o,
		compiler: compiler,
		log:      o.Logger,
		proxy: proxy.New(proxy.Options{Identity: o.Identity, Sink: o.Sink, Logger: o.Logger,
			Budgets: budgetsOrNil(o.Budgets), IdentityTokens: o.IdentityTokens, Approvals: o.Approvals,
			Callers: o.Callers, Users: o.Users, Probes: o.Probes, Tasks: o.Tasks}),
	}, nil
}

// budgetsOrNil avoids passing a typed nil pointer as the proxy's interface.
func budgetsOrNil(m *budget.Manager) proxy.Budgets {
	if m == nil {
		return nil
	}
	return m
}

// Proxy returns the sidecar's proxy.
func (s *Sidecar) Proxy() *proxy.Proxy { return s.proxy }

// apply compiles and enforces a bundle. A bundle that does not compile is
// rejected and the previous configuration stays in force.
func (s *Sidecar) apply(b *config.Bundle) error {
	snap, err := config.Build(s.compiler, b)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.lastError = err.Error()
		return fmt.Errorf("configuration %s rejected: %w", b.Version, err)
	}
	s.lastError = ""
	s.proxy.Update(snap)
	s.log.Info("configuration applied", "version", snap.Version, "agent", snap.Agent.Namespace+"/"+snap.Agent.Name)
	return nil
}

// Listener names.
const (
	ListenerProxy    = "proxy"
	ListenerAdmin    = "admin"
	ListenerOutbound = "outbound"
	ListenerInbound  = "inbound"
)

type server struct {
	name     string
	listener net.Listener
	serve    func(context.Context) error
}

// Listen opens the sidecar's listeners. Run calls it if it was not called.
func (s *Sidecar) Listen() error {
	if s.servers != nil {
		return nil
	}
	var servers []server
	fail := func(err error) error {
		for _, srv := range servers {
			_ = srv.listener.Close()
		}
		return err
	}
	add := func(name, addr string, serve func(net.Listener) func(context.Context) error) error {
		if addr == "" {
			return nil
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("%s listener: %w", name, err)
		}
		servers = append(servers, server{name: name, listener: l, serve: serve(l)})
		return nil
	}

	proxySrv := &http.Server{Handler: s.proxy.Handler(), ReadHeaderTimeout: 30 * time.Second}
	if err := add(ListenerProxy, s.opts.ProxyAddr, func(l net.Listener) func(context.Context) error {
		return httpServe(proxySrv, l)
	}); err != nil {
		return fail(err)
	}
	adminSrv := &http.Server{Handler: s.adminHandler(), ReadHeaderTimeout: 10 * time.Second}
	if err := add(ListenerAdmin, s.opts.AdminAddr, func(l net.Listener) func(context.Context) error {
		return httpServe(adminSrv, l)
	}); err != nil {
		return fail(err)
	}
	if err := add(ListenerOutbound, s.opts.OutboundAddr, func(l net.Listener) func(context.Context) error {
		o := &intercept.Outbound{Authorizer: s.proxy, Logger: s.log}
		return func(ctx context.Context) error { return o.Serve(ctx, l) }
	}); err != nil {
		return fail(err)
	}
	if s.opts.InboundAddr != "" {
		listeners, err := listenPerFamily(s.opts.InboundAddr)
		if err != nil {
			return fail(fmt.Errorf("%s listener: %w", ListenerInbound, err))
		}
		first := len(servers)
		for _, l := range listeners {
			servers = append(servers, server{name: ListenerInbound, listener: l})
		}
		var reserved []uint16
		for _, srv := range servers {
			if a, ok := srv.listener.Addr().(*net.TCPAddr); ok {
				reserved = append(reserved, uint16(a.Port))
			}
		}
		for i, l := range listeners {
			in := &intercept.Inbound{Handler: s.proxy.Inbound, Logger: s.log, ReservedPorts: reserved,
				RelayOpaque: s.proxy.AcceptsUnauthenticated}
			servers[first+i].serve = func(ctx context.Context) error { return in.Serve(ctx, l) }
		}
	}
	s.servers = servers
	return nil
}

// listenPerFamily listens on an address, and on one without a host with a socket
// for IPv4 and one for IPv6. gVisor does not report the original destination of
// redirected IPv4 connections that a socket for both accepts.
func listenPerFamily(addr string) ([]net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host != "" {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		return []net.Listener{l}, nil
	}
	v4, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, err
	}
	v6, err := net.Listen("tcp6", net.JoinHostPort("", strconv.Itoa(v4.Addr().(*net.TCPAddr).Port)))
	if errors.Is(err, syscall.EAFNOSUPPORT) {
		return []net.Listener{v4}, nil
	}
	if err != nil {
		_ = v4.Close()
		return nil, err
	}
	return []net.Listener{v4, v6}, nil
}

// Addr returns the address of an open listener, or nil.
func (s *Sidecar) Addr(name string) net.Addr {
	for _, srv := range s.servers {
		if srv.name == name {
			return srv.listener.Addr()
		}
	}
	return nil
}

// Run serves until ctx is canceled.
func (s *Sidecar) Run(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	servers := s.servers
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go s.opts.Source.Run(ctx, func(b *config.Bundle) error {
		err := s.apply(b)
		if err != nil {
			s.log.Error("applying configuration failed", "error", err)
		}
		return err
	})
	go s.expireRuns(ctx)

	s.log.Info("sidecar started", "version", version.String(), "pod", s.opts.Identity.Namespace+"/"+s.opts.Identity.Pod)
	errs := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			if err := srv.serve(ctx); err != nil {
				errs <- fmt.Errorf("%s: %w", srv.name, err)
				return
			}
			errs <- nil
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errs:
		cancel()
	}
	s.shutdown()
	return runErr
}

// shutdown ends the runs of a task or scheduled pod: the run of the pod, and
// those that the agent named itself, which no other pod continues.
func (s *Sidecar) shutdown() {
	snap := s.proxy.Config()
	if snap == nil {
		return
	}
	if snap.Agent.Mode == kapv1alpha1.AgentModeTask || snap.Agent.Mode == kapv1alpha1.AgentModeScheduled {
		s.proxy.EndRuns()
	}
}

func (s *Sidecar) expireRuns(ctx context.Context) {
	interval := min(s.opts.RunIdleTimeout/2, time.Minute)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.proxy.ExpireRuns(s.opts.RunIdleTimeout)
		}
	}
}

// httpServe returns a function that serves srv on l until its context is
// canceled, then drains in-flight requests.
func httpServe(srv *http.Server, l net.Listener) func(context.Context) error {
	return func(ctx context.Context) error {
		done := make(chan error, 1)
		go func() { done <- srv.Serve(l) }()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
			return nil
		}
	}
}

// Status is reported by the admin status endpoint.
type Status struct {
	Version       string          `json:"version"`
	Ready         bool            `json:"ready"`
	ConfigVersion string          `json:"configVersion,omitempty"`
	Agent         string          `json:"agent,omitempty"`
	Mode          string          `json:"mode,omitempty"`
	ActiveRuns    int             `json:"activeRuns"`
	LastError     string          `json:"lastError,omitempty"`
	Budgets       []budget.Status `json:"budgets,omitempty"`
	// Lockdown is the reason why every request of the pod is denied.
	Lockdown string `json:"lockdown,omitempty"`
}

func (s *Sidecar) status() Status {
	st := Status{Version: version.String(), ActiveRuns: s.proxy.Tracker().Len(), Lockdown: s.proxy.LockdownReason()}
	if snap := s.proxy.Config(); snap != nil {
		st.Ready = true
		st.ConfigVersion = snap.Version
		st.Agent = snap.Agent.Namespace + "/" + snap.Agent.Name
		st.Mode = string(snap.Agent.Mode)
	}
	s.mu.Lock()
	st.LastError = s.lastError
	s.mu.Unlock()
	if s.opts.Budgets != nil {
		st.Budgets = s.opts.Budgets.Status()
	}
	return st
}

func (s *Sidecar) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz/live", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /healthz/ready", func(w http.ResponseWriter, _ *http.Request) {
		if s.proxy.Config() == nil {
			http.Error(w, "waiting for configuration", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.writeMetrics(w)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.status())
	})
	return mux
}
