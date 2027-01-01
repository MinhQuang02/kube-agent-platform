//go:build load

package load

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const (
	agentsPerNamespace = 20
	// workers bounds the concurrent requests of the test to the API server.
	workers = 32
	// liveChanges is the number of changes that are made under load.
	liveChanges = 40
)

// scenario is the size of the fleet and its load.
type scenario struct {
	agents, replicas int
	// rate is the number of model and tool calls of an agent per second.
	rate     float64
	duration time.Duration
}

func scenarioFromEnv(t *testing.T, agents int) scenario {
	t.Helper()
	s := scenario{agents: agents, replicas: 2, rate: 1, duration: time.Minute}
	parse := func(name string, set func(string) error) {
		if v := os.Getenv(name); v != "" {
			if err := set(v); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	parse("KAP_LOAD_AGENTS", func(v string) (err error) { s.agents, err = strconv.Atoi(v); return })
	parse("KAP_LOAD_REPLICAS", func(v string) (err error) { s.replicas, err = strconv.Atoi(v); return })
	parse("KAP_LOAD_RATE", func(v string) (err error) { s.rate, err = strconv.ParseFloat(v, 64); return })
	parse("KAP_LOAD_DURATION", func(v string) (err error) { s.duration, err = time.ParseDuration(v); return })
	return s
}

// fleet is the state that the phases of the test share.
type fleet struct {
	scenario
	platform *platform
	db       *pgxpool.Pool
	sidecars []*simulated
	totals   totals
	report   report
}

// TestFleet creates a fleet, connects its sidecars, puts it under load, changes its
// agents, and checks that everything was recorded exactly once. Its results depend
// on the machine, which also runs the API server, the database and the sidecars.
func TestFleet(t *testing.T) {
	f := newFleet(t, scenarioFromEnv(t, 200))
	f.create(t)
	f.startPods(t)
	stopSidecars := f.connect(t)
	f.changeAll(t, "idle")
	stopLoad := f.work()
	f.steady(t)
	f.liveChanges(t)
	stopLoad()
	f.awaitRecorded(t, 2*time.Minute)
	stopSidecars()
	f.verify(t)
}

// newFleet starts a platform for a fleet.
func newFleet(t *testing.T, s scenario) *fleet {
	t.Helper()
	f := &fleet{scenario: s, platform: startPlatform(t, s.replicas)}
	f.report.add("Fleet", "Agents, each with one pod", strconv.Itoa(s.agents))
	f.report.add("Fleet", "Server replicas", strconv.Itoa(s.replicas))
	f.report.add("Fleet", "CPUs of the machine", strconv.Itoa(runtime.NumCPU()))
	t.Cleanup(func() { f.report.write(t) })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var err error
	if f.db, err = pgxpool.New(ctx, f.platform.databaseURL); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.db.Close)
	go func() {
		for ctx.Err() == nil {
			for _, p := range f.platform.processes() {
				p.sample()
			}
			time.Sleep(time.Second)
		}
	}()
	return f
}

// work lets all agents work. The returned function ends their runs.
func (f *fleet) work() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var working sync.WaitGroup
	for _, s := range f.sidecars {
		working.Go(func() { s.work(ctx, f.rate) })
	}
	return func() { cancel(); working.Wait() }
}

// each calls fn for every index below n from a limited number of workers.
func each(t *testing.T, n int, fn func(i int) error) {
	t.Helper()
	var wg sync.WaitGroup
	next, errs := make(chan int), make(chan error, n)
	for range workers {
		wg.Go(func() {
			for i := range next {
				if err := fn(i); err != nil {
					errs <- err
				}
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	select {
	case err := <-errs:
		t.Fatalf("%d of %d failed, one with: %v", len(errs)+1, n, err)
	default:
	}
}

func (f *fleet) namespaceOf(i int) string { return fmt.Sprintf("team-%d", i/agentsPerNamespace) }
func agentName(i int) string              { return fmt.Sprintf("agent-%d", i) }

// create creates the agents with the resources that they use, and waits until the
// controller has created their workloads.
func (f *fleet) create(t *testing.T) {
	ctx, c := context.Background(), f.platform.client
	each(t, (f.agents+agentsPerNamespace-1)/agentsPerNamespace, func(i int) error {
		ns := fmt.Sprintf("team-%d", i)
		meta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: ns} }
		all := metav1.LabelSelector{}
		credentials := &kapv1beta1.SecretKeyReference{Name: "credentials", Key: "key"}
		objs := []client.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
			&corev1.Secret{ObjectMeta: meta("credentials"), StringData: map[string]string{"key": "value"}},
			&kapv1beta1.ModelProvider{ObjectMeta: meta("models"), Spec: kapv1beta1.ModelProviderSpec{
				Type: kapv1beta1.ProviderTypeOpenAI, BaseURL: "https://models.example.com/v1", CredentialsRef: credentials,
				Models: []kapv1beta1.ModelDefinition{{Name: "model-1",
					Pricing: &kapv1beta1.ModelPricing{InputPerMillionTokens: "2.5", OutputPerMillionTokens: "5"}}},
			}},
			&kapv1beta1.ToolServer{ObjectMeta: meta("tools"), Spec: kapv1beta1.ToolServerSpec{
				URL: "https://tools.example.com/mcp", CredentialsRef: credentials}},
			&kapv1beta1.AgentBudget{ObjectMeta: meta("monthly"), Spec: kapv1beta1.AgentBudgetSpec{
				AgentSelector: all, Period: kapv1beta1.BudgetPeriodMonthly,
				Limit: kapv1beta1.BudgetLimit{Cost: ptr.To(kapv1beta1.Money("1000000"))},
			}},
		}
		for p := range 2 {
			policy := &kapv1beta1.AgentPolicy{ObjectMeta: meta(fmt.Sprintf("policy-%d", p)),
				Spec: kapv1beta1.AgentPolicySpec{AgentSelector: all}}
			for r := range 5 {
				policy.Spec.Rules = append(policy.Spec.Rules, kapv1beta1.PolicyRule{
					Name: fmt.Sprintf("rule-%d", r), Action: kapv1beta1.RuleActionDeny,
					Match: kapv1beta1.RuleMatch{Tools: []string{fmt.Sprintf("tools/delete_%d", r)}},
					When:  `request.tool.arguments.project != "OPS"`,
				})
			}
			objs = append(objs, policy)
		}
		for _, obj := range objs {
			if err := c.Create(ctx, obj); err != nil {
				return err
			}
		}
		return nil
	})

	measure := f.measure()
	start := time.Now()
	each(t, f.agents, func(i int) error {
		return c.Create(ctx, &kapv1beta1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: agentName(i), Namespace: f.namespaceOf(i), Labels: map[string]string{"app": agentName(i)}},
			Spec: kapv1beta1.AgentSpec{
				Mode: kapv1beta1.AgentModeService,
				Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "agent", Image: "agent:1"}}}}},
				Models: []kapv1beta1.ModelAccess{{Provider: "models", Allow: []string{"model-1"}}},
				Tools:  []kapv1beta1.ToolAccess{{Server: "tools", Allow: []string{"search"}}},
				Limits: &kapv1beta1.RunLimits{MaxSteps: ptr.To[int32](200), MaxToolCalls: ptr.To[int32](100)},
			},
		})
	})
	eventually(t, 15*time.Minute, "the workloads of the agents", func() error {
		list := &appsv1.DeploymentList{}
		if err := c.List(ctx, list); err != nil {
			return err
		}
		if n := len(list.Items); n < f.agents {
			return fmt.Errorf("%d of %d agents have a workload", n, f.agents)
		}
		return nil
	})
	f.report.add("Creation of the fleet", "Time until all agents have a workload", seconds(time.Since(start)))
	measure("Creation of the fleet")
}

// startPods plays the part of the kubelet and the Deployment controller: it creates
// a pod for each agent, and reports it ready.
func (f *fleet) startPods(t *testing.T) {
	ctx, c := context.Background(), f.platform.client
	dir := t.TempDir()
	f.sidecars = make([]*simulated, f.agents)
	each(t, f.agents, func(i int) error {
		ns, name := f.namespaceOf(i), agentName(i)
		deployment := &appsv1.Deployment{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, deployment); err != nil {
			return err
		}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name + "-0", Namespace: ns, Labels: deployment.Spec.Template.Labels},
			Spec: deployment.Spec.Template.Spec}
		if err := c.Create(ctx, pod); err != nil {
			return err
		}
		account := controller.ServiceAccountName(&kapv1beta1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}})
		token, err := f.platform.clientset.CoreV1().ServiceAccounts(ns).CreateToken(ctx, account, &authenticationv1.TokenRequest{
			Spec: authenticationv1.TokenRequestSpec{
				Audiences: []string{"kap-server"}, ExpirationSeconds: ptr.To[int64](6 * 3600),
				BoundObjectRef: &authenticationv1.BoundObjectReference{Kind: "Pod", APIVersion: "v1", Name: pod.Name, UID: pod.UID},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			return err
		}
		f.sidecars[i] = newSimulated(t, f.platform, dir, ns, name, pod.Name, token.Status.Token, &f.totals)
		return nil
	})
}

// connect starts all sidecars at once, as after an outage of the server, and reports
// the workloads ready meanwhile, so that the status of all agents changes. The
// returned function stops the sidecars.
func (f *fleet) connect(t *testing.T) (stop func()) {
	sidecars, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var running sync.WaitGroup
	measure := f.measure()
	start := time.Now()
	for _, s := range f.sidecars {
		running.Go(func() { s.run(sidecars) })
	}
	ctx, c := context.Background(), f.platform.client
	each(t, f.agents, func(i int) error {
		deployment := &appsv1.Deployment{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: f.namespaceOf(i), Name: agentName(i)}, deployment); err != nil {
			return err
		}
		deployment.Status = appsv1.DeploymentStatus{ObservedGeneration: deployment.Generation, Replicas: 1, UpdatedReplicas: 1,
			ReadyReplicas: 1, AvailableReplicas: 1,
			Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: "MinimumReplicasAvailable"}}}
		return c.Status().Update(ctx, deployment)
	})
	var delays []time.Duration
	eventually(t, 10*time.Minute, "the first configuration of all sidecars", func() error {
		delays = delays[:0]
		for _, s := range f.sidecars {
			if at := s.firstApplied(); !at.IsZero() {
				delays = append(delays, at.Sub(start))
			}
		}
		if len(delays) < len(f.sidecars) {
			return fmt.Errorf("%d of %d sidecars have a configuration", len(delays), len(f.sidecars))
		}
		return nil
	})
	f.report.latencies("All sidecars connect at once", "Time to the first configuration", delays)
	eventually(t, 10*time.Minute, "all agents to be ready", func() error {
		list := &kapv1beta1.AgentList{}
		if err := c.List(ctx, list); err != nil {
			return err
		}
		ready := 0
		for i := range list.Items {
			if slices.ContainsFunc(list.Items[i].Status.Conditions, func(c metav1.Condition) bool {
				return c.Type == kapv1beta1.ConditionReady && c.Status == metav1.ConditionTrue
			}) {
				ready++
			}
		}
		if ready < f.agents {
			return fmt.Errorf("%d of %d agents are ready", ready, f.agents)
		}
		return nil
	})
	f.report.add("All sidecars connect at once", "Time until all agents are ready", seconds(time.Since(start)))
	f.settle(t)
	measure("All sidecars connect at once")
	return func() { cancel(); running.Wait() }
}

// settle waits until the servers have handled all changes.
func (f *fleet) settle(t *testing.T) {
	t.Helper()
	cpu := func() (sum float64) {
		for _, p := range f.platform.servers {
			used, _ := p.usage()
			sum += used
		}
		return sum
	}
	last := cpu()
	eventually(t, 10*time.Minute, "the servers to be idle", func() error {
		time.Sleep(2 * time.Second)
		now := cpu()
		defer func() { last = now }()
		if now-last > 0.4 {
			return fmt.Errorf("the servers used %.1f s of CPU time in 2 s", now-last)
		}
		return nil
	})
}

// change sets the marker of an agent and returns how long its sidecar took to apply
// the configuration.
func (f *fleet) change(ctx context.Context, i int, marker string) (time.Duration, error) {
	s := f.sidecars[i]
	applied := s.await(marker)
	agent := &kapv1beta1.Agent{ObjectMeta: metav1.ObjectMeta{Name: s.agent, Namespace: s.namespace}}
	patch := fmt.Appendf(nil, `{"metadata":{"labels":{%q:%q}}}`, markerLabel, marker)
	start := time.Now()
	if err := f.platform.client.Patch(ctx, agent, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return 0, err
	}
	select {
	case at := <-applied:
		return at.Sub(start), nil
	case <-time.After(5 * time.Minute):
		return 0, fmt.Errorf("the sidecar of %s/%s did not receive the change", s.namespace, s.agent)
	}
}

// changeAll changes all agents at once, as a deployment of a whole fleet does.
func (f *fleet) changeAll(t *testing.T, marker string) {
	const phase = "All agents are changed at once"
	measure := f.measure()
	start := time.Now()
	var mu sync.Mutex
	var delays []time.Duration
	each(t, f.agents, func(i int) error {
		d, err := f.change(context.Background(), i, marker)
		mu.Lock()
		defer mu.Unlock()
		delays = append(delays, d)
		return err
	})
	f.report.add(phase, "Time until all sidecars have the change", seconds(time.Since(start)))
	f.report.latencies(phase, "Time from a change to its sidecar", delays)
	f.settle(t)
	measure(phase)
}

// steady measures the recording of steps under constant load.
func (f *fleet) steady(t *testing.T) {
	const phase = "Constant load"
	// The first runs start, and budgets are leased, before the measurement.
	time.Sleep(5 * time.Second)
	measure := f.measure()
	type sample struct {
		at      time.Time
		emitted int64
	}
	var samples []sample
	var lags []time.Duration
	var backlog int64
	before, start, commits := f.totals.steps.Load(), time.Now(), f.commits(t)
	for time.Since(start) < f.duration {
		samples = append(samples, sample{time.Now(), f.totals.steps.Load()})
		recorded := f.recorded(t)
		now := time.Now()
		backlog = max(backlog, samples[len(samples)-1].emitted-recorded)
		// Steps were recorded with the delay since as many were emitted.
		i, _ := slices.BinarySearchFunc(samples, recorded, func(s sample, n int64) int { return int(s.emitted - n) })
		if i > 0 && i < len(samples) {
			lags = append(lags, now.Sub(samples[i-1].at))
		}
		time.Sleep(100 * time.Millisecond)
	}
	elapsed := time.Since(start).Seconds()
	f.report.add(phase, "Steps per second", fmt.Sprintf("%.0f", float64(f.totals.steps.Load()-before)/elapsed))
	f.report.add(phase, "Database transactions per second", fmt.Sprintf("%.0f", float64(f.commits(t)-commits)/elapsed))
	f.report.latencies(phase, "Time until a step is recorded", lags)
	f.report.add(phase, "Steps waiting at most", strconv.FormatInt(backlog, 10))
	measure(phase)
}

// liveChanges changes single agents while the fleet is under load.
func (f *fleet) liveChanges(t *testing.T) {
	const phase = "Single changes under load"
	var delays []time.Duration
	for n := range liveChanges {
		d, err := f.change(context.Background(), rand.N(f.agents), fmt.Sprintf("live-%d", n))
		if err != nil {
			t.Fatal(err)
		}
		delays = append(delays, d)
		time.Sleep(100 * time.Millisecond)
	}
	f.report.latencies(phase, "Time from a change to its sidecar", delays)
}

// recorded returns the number of steps in the audit chains, which are all recorded
// steps.
func (f *fleet) recorded(t *testing.T) int64 {
	t.Helper()
	return f.count(t, `SELECT coalesce(sum(seq), 0)::bigint FROM kap_audit_chains`)
}

func (f *fleet) commits(t *testing.T) int64 {
	t.Helper()
	return f.count(t, `SELECT xact_commit FROM pg_stat_database WHERE datname = current_database()`)
}

func (f *fleet) count(t *testing.T, query string) int64 {
	t.Helper()
	var n int64
	if err := f.db.QueryRow(context.Background(), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// awaitRecorded waits until all emitted steps are recorded.
func (f *fleet) awaitRecorded(t *testing.T, timeout time.Duration) {
	t.Helper()
	start := time.Now()
	eventually(t, timeout, "all steps to be recorded", func() error {
		if recorded, emitted := f.recorded(t), f.totals.steps.Load(); recorded != emitted {
			return fmt.Errorf("%d of %d steps are recorded", recorded, emitted)
		}
		return nil
	})
	t.Logf("all steps were recorded %s after the load ended", time.Since(start).Round(time.Millisecond))
}

// verify checks that the records, their totals, the audit chains and the budget
// ledger contain every step exactly once.
func (f *fleet) verify(t *testing.T) {
	for _, s := range f.sidecars {
		if n := s.sink.Dropped(); n > 0 {
			t.Errorf("the sidecar of %s/%s dropped %d steps", s.namespace, s.agent, n)
		}
	}
	for _, check := range []struct {
		what, query string
		want        int64
	}{
		{"steps", `SELECT count(*) FROM kap_steps`, f.totals.steps.Load()},
		{"runs", `SELECT count(*) FROM kap_runs WHERE ended_at IS NOT NULL`, f.totals.runs.Load()},
		{"calls in runs", `SELECT coalesce(sum(steps), 0)::bigint FROM kap_runs`, f.totals.calls.Load()},
		{"cost of runs", `SELECT coalesce(sum(cost_micros), 0)::bigint FROM kap_runs`, f.totals.cost.Load()},
		{"calls in hourly totals", `SELECT coalesce(sum(steps), 0)::bigint FROM kap_agent_hourly`, f.totals.calls.Load()},
		{"cost in hourly totals", `SELECT coalesce(sum(cost_micros), 0)::bigint FROM kap_agent_hourly`, f.totals.cost.Load()},
		{"cost in the budget ledger", `SELECT coalesce(sum(consumed_cost), 0)::bigint FROM kap_budget_holders
			JOIN kap_budget_ledgers USING (budget_uid, subject, period_start) WHERE budget = 'monthly'`, f.totals.cost.Load()},
		{"tokens in the budget ledger", `SELECT coalesce(sum(consumed_tokens), 0)::bigint FROM kap_budget_holders
			JOIN kap_budget_ledgers USING (budget_uid, subject, period_start) WHERE budget = 'monthly'`, f.totals.tokens.Load()},
	} {
		if got := f.count(t, check.query); got != check.want {
			t.Errorf("%s = %d, want %d", check.what, got, check.want)
		}
	}

	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{URL: f.platform.databaseURL})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	each(t, f.agents, func(i int) error {
		ns, agent := f.namespaceOf(i), agentName(i)
		var records []audit.Record
		for {
			page, err := st.AuditRecords(ctx, ns, agent, int64(len(records))+1, store.MaxPageSize)
			if err != nil {
				return err
			}
			records = append(records, page...)
			if len(page) < store.MaxPageSize {
				break
			}
		}
		if r := audit.Verify(records, nil, audit.VerifyOptions{Namespace: ns, Agent: agent}); len(r.Problems) > 0 {
			return fmt.Errorf("the audit chain of %s/%s is broken: %v", ns, agent, r.Problems)
		}
		return nil
	})
	f.report.add("Records", "Steps, runs, costs and audit chains", fmt.Sprintf("%d steps of %d runs, each recorded once",
		f.totals.steps.Load(), f.totals.runs.Load()))
	f.report.add("Records", "Size of the database", fmt.Sprintf("%d MiB", f.count(t, `SELECT pg_database_size(current_database())`)>>20))
}

// measure starts to measure the resources of the platform. The returned function
// reports them.
func (f *fleet) measure() func(phase string) {
	before := map[*process]float64{}
	for _, p := range f.platform.processes() {
		before[p], _ = p.usage()
	}
	start := time.Now()
	return func(phase string) {
		elapsed := time.Since(start).Seconds()
		var cpu, memory float64
		for _, p := range f.platform.processes() {
			used, peak := p.usage()
			if p == f.platform.controller {
				f.report.add(phase, "CPU time of the controller", fmt.Sprintf("%.1f s (%.2f CPUs)", used-before[p], (used-before[p])/elapsed))
				f.report.add(phase, "Peak memory of the controller", fmt.Sprintf("%.0f MiB", peak/(1<<20)))
				continue
			}
			cpu += used - before[p]
			memory = max(memory, peak)
		}
		f.report.add(phase, "CPU time of the servers", fmt.Sprintf("%.1f s (%.2f CPUs)", cpu, cpu/elapsed))
		f.report.add(phase, "Peak memory of a server", fmt.Sprintf("%.0f MiB", memory/(1<<20)))
	}
}

// report collects the results.
type report struct {
	rows [][3]string
}

func (r *report) add(phase, name, value string) {
	r.rows = append(r.rows, [3]string{phase, name, value})
}

func (r *report) latencies(phase, name string, d []time.Duration) {
	if len(d) == 0 {
		return
	}
	slices.Sort(d)
	r.add(phase, name+", p50 / p99 / maximum", fmt.Sprintf("%s / %s / %s", seconds(d[len(d)/2]), seconds(d[(len(d)*99)/100]), seconds(d[len(d)-1])))
}

func seconds(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

// write logs the results, and appends them in Markdown to the file that
// KAP_LOAD_REPORT names.
func (r *report) write(t *testing.T) {
	var b strings.Builder
	b.WriteString("| Phase | Measurement | Result |\n|---|---|---|\n")
	for _, row := range r.rows {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", row[0], row[1], row[2])
	}
	t.Log("\n" + b.String())
	path := os.Getenv("KAP_LOAD_REPORT")
	if path == "" {
		return
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = out.WriteString(b.String() + "\n")
		_ = out.Close()
	}
	if err != nil {
		t.Errorf("writing the report: %v", err)
	}
}
