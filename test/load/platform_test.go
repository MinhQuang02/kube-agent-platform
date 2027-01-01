//go:build load

// Package load measures the control plane under the load of a large fleet. It
// runs the controller and the server as processes against the API server and the
// etcd of envtest and a PostgreSQL database, and simulates the sidecars of the
// fleet with the client code of the real one. No pod is started.
package load

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
)

const (
	systemNamespace = "kap-system"
	// memoryLimit is what the components set for themselves in a container with the
	// memory limit of the chart, 256 MiB.
	memoryLimit = "230MiB"
)

// platform is a running control plane.
type platform struct {
	client    client.Client
	clientset *kubernetes.Clientset
	// databaseURL connects to the database directly. The servers connect to it
	// through a relay each.
	databaseURL string
	databases   []*relay
	// databaseHost is the address of the database.
	databaseHost string
	controller   *process
	servers      []*process
	// service distributes the connections of sidecars to the servers, as the
	// Service of the platform does.
	service *relay
	ca      []byte
}

func (p *platform) serverURL() string { return "https://localhost:" + p.service.port() }

func (p *platform) processes() []*process { return append([]*process{p.controller}, p.servers...) }

func startPlatform(t *testing.T, replicas int) *platform {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" || os.Getenv("KAP_TEST_DATABASE_URL") == "" {
		t.Skip("KUBEBUILDER_ASSETS and KAP_TEST_DATABASE_URL are required")
	}
	ctx := context.Background()
	p := &platform{}

	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting the API server: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Logf("stopping the API server: %v", err)
		}
	})
	scheme := k8sruntime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1beta1.AddToScheme(scheme))
	cfg.QPS = -1
	if p.client, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		t.Fatal(err)
	}
	if p.clientset, err = kubernetes.NewForConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := p.client.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: systemNamespace}}); err != nil {
		t.Fatal(err)
	}

	p.databaseURL = createDatabase(t)
	u, err := url.Parse(p.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	p.databaseHost = u.Host

	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	writeFile(t, kubeconfig, env.KubeConfig)
	ca, err := certs.NewCA("kap-load", 24*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	serving, err := certs.NewServing(ca, []string{"localhost"}, 24*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p.ca = ca.Cert
	writeFile(t, filepath.Join(dir, "tls.crt"), serving.Cert)
	writeFile(t, filepath.Join(dir, "tls.key"), serving.Key)

	logs := os.Getenv("KAP_LOAD_LOGS")
	if logs == "" {
		logs = dir
	}
	environ := append(os.Environ(), "KUBECONFIG="+kubeconfig, "POD_NAMESPACE="+systemNamespace, "GOMEMLIMIT="+memoryLimit)
	metrics := freeAddress(t)
	p.controller = &process{
		name: "controller", binary: build(t, dir, "controller"), metrics: metrics, env: environ, log: filepath.Join(logs, "controller.log"),
		args: []string{"--enable-webhooks=false", "--metrics-secure=false", "--metrics-bind-address=" + metrics,
			"--health-probe-bind-address=0"},
	}
	p.controller.start(t)

	p.service = newRelay(t)
	server := build(t, dir, "server")
	for i := range replicas {
		address, metrics, probes := freeAddress(t), freeAddress(t), freeAddress(t)
		database := newRelay(t)
		database.setBackends(p.databaseHost)
		p.databases = append(p.databases, database)
		u.Host = "127.0.0.1:" + database.port()
		s := &process{
			name: fmt.Sprintf("server-%d", i), binary: server, metrics: metrics, probes: probes, address: address,
			env: append(slices.Clone(environ), "KAP_DATABASE_URL="+u.String()),
			log: filepath.Join(logs, fmt.Sprintf("server-%d.log", i)),
			args: []string{"--address=" + address, "--tls-cert-file=" + filepath.Join(dir, "tls.crt"),
				"--tls-key-file=" + filepath.Join(dir, "tls.key"), "--metrics-secure=false", "--metrics-bind-address=" + metrics,
				"--health-probe-bind-address=" + probes},
		}
		p.servers = append(p.servers, s)
		s.start(t)
	}
	p.awaitServers(t)
	return p
}

// awaitServers waits until all servers are ready, and then sends them requests.
func (p *platform) awaitServers(t *testing.T) { p.awaitReady(t, p.servers...) }

// awaitReady waits until servers are ready, and then sends requests only to them.
func (p *platform) awaitReady(t *testing.T, servers ...*process) {
	t.Helper()
	var ready []string
	for _, s := range servers {
		eventually(t, 2*time.Minute, s.name+" to be ready", func() error {
			resp, err := http.Get("http://" + s.probes + "/readyz")
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				return errors.New(resp.Status)
			}
			return nil
		})
		ready = append(ready, s.address)
	}
	p.service.setBackends(ready...)
}

func createDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("KAP_TEST_DATABASE_URL")
	name := "kap_load_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	admin := func(statement string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, base)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
		_, err = conn.Exec(ctx, statement)
		return err
	}
	if err := admin("CREATE DATABASE " + name); err != nil {
		t.Fatalf("creating the database: %v", err)
	}
	t.Cleanup(func() {
		if err := admin("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Logf("dropping the database: %v", err)
		}
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func build(t *testing.T, dir, command string) string {
	t.Helper()
	path := filepath.Join(dir, command)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", path, "../../cmd/"+command).CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", command, err, out)
	}
	return path
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// process is a component of the platform. Its resource usage is read from its
// metrics endpoint.
type process struct {
	name, binary, log        string
	address, metrics, probes string
	args, env                []string

	cmd  *exec.Cmd
	done chan struct{}

	mu sync.Mutex
	// cpu is the CPU time of the current process, and finished that of the
	// earlier ones.
	cpu, finished float64
	memory, peak  float64
}

func (p *process) start(t *testing.T) {
	t.Helper()
	out, err := os.OpenFile(p.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	p.cmd = exec.Command(p.binary, p.args...)
	p.cmd.Env, p.cmd.Stdout, p.cmd.Stderr = p.env, out, out
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("starting %s: %v", p.name, err)
	}
	done, cmd := make(chan struct{}), p.cmd
	p.done = done
	go func() {
		_ = cmd.Wait()
		_ = out.Close()
		close(done)
	}()
	t.Cleanup(p.kill)
}

func (p *process) kill() {
	p.sample()
	_ = p.cmd.Process.Kill()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished += p.cpu
	p.cpu, p.memory = 0, 0
}

// sample reads the CPU time and the memory of the process.
func (p *process) sample() {
	resp, err := http.Get("http://" + p.metrics + "/metrics")
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(resp.Body)
	if err != nil {
		return
	}
	cpu, memory := families["process_cpu_seconds_total"], families["process_resident_memory_bytes"]
	if cpu == nil || memory == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cpu, p.memory = cpu.Metric[0].GetCounter().GetValue(), memory.Metric[0].GetGauge().GetValue()
	p.peak = max(p.peak, p.memory)
}

// usage returns the CPU time used so far and the peak memory since the last call.
func (p *process) usage() (cpu, peak float64) {
	p.sample()
	p.mu.Lock()
	defer p.mu.Unlock()
	cpu, peak = p.finished+p.cpu, p.peak
	p.peak = p.memory
	return cpu, peak
}

// relay forwards TCP connections to its backends in turn. Without backends it
// closes the open connections and refuses new ones.
type relay struct {
	listeners []net.Listener

	mu       sync.Mutex
	backends []string
	next     int
	open     map[net.Conn]struct{}
	// lost contains the backends that are lost, with a channel that is closed when
	// they return.
	lost map[string]chan struct{}
}

func newRelay(t *testing.T) *relay {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{listeners: []net.Listener{l}, open: map[net.Conn]struct{}{}, lost: map[string]chan struct{}{}}
	// Clients that resolve localhost may try IPv6 first.
	if l6, err := net.Listen("tcp", net.JoinHostPort("::1", r.port())); err == nil {
		r.listeners = append(r.listeners, l6)
	}
	for _, l := range r.listeners {
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go r.forward(c)
			}
		}()
	}
	return r
}

func (r *relay) port() string { return strconv.Itoa(r.listeners[0].Addr().(*net.TCPAddr).Port) }

func (r *relay) setBackends(addresses ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backends = addresses
	if len(addresses) == 0 {
		for c := range r.open {
			_ = c.Close()
		}
	}
}

// reconnect closes the open connections, so that clients connect to all backends
// again. After a backend was away, they would otherwise stay with the others.
func (r *relay) reconnect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.open {
		_ = c.Close()
	}
}

// lose makes a backend disappear as if its node failed: its connections stay open,
// but nothing is transmitted any more.
func (r *relay) lose(backend string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lost[backend] = make(chan struct{})
}

// restore makes a lost backend reachable again. Its earlier connections end.
func (r *relay) restore(backend string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.lost[backend])
	delete(r.lost, backend)
}

// returned returns a channel that is closed when a lost backend returns, or nil if it
// is not lost.
func (r *relay) returned(backend string) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.lost[backend]; ok {
		return ch
	}
	return nil
}

func (r *relay) track(c net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.backends) == 0 {
		return false
	}
	r.open[c] = struct{}{}
	return true
}

func (r *relay) untrack(c net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.open, c)
}

func (r *relay) forward(c net.Conn) {
	defer func() { _ = c.Close() }()
	r.mu.Lock()
	backend := ""
	if len(r.backends) > 0 {
		backend = r.backends[r.next%len(r.backends)]
		r.next++
	}
	r.mu.Unlock()
	if backend == "" || !r.track(c) {
		return
	}
	defer r.untrack(c)
	up, err := net.Dial("tcp", backend)
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	if !r.track(up) {
		return
	}
	defer r.untrack(up)
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if returned := r.returned(backend); returned != nil {
				<-returned
				return
			}
			if n > 0 {
				if _, err := dst.Write(buf[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go pipe(up, c)
	go pipe(c, up)
	<-done
}

func eventually(t *testing.T, timeout time.Duration, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %v", what, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
