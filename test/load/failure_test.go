//go:build load

package load

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

// failure interrupts a part of the platform for some time.
type failure struct {
	name string
	// begin and end interrupt and restore the part.
	begin, end func(t *testing.T)
	duration   time.Duration
	// interrupts is set if budgets may deny calls meanwhile.
	interrupts bool
}

// limitedCost is a budget of the agents of the first namespace that they exhaust
// during the test, in millionths of a dollar.
const limitedCost = 8_000_000

// TestFailures interrupts parts of the platform while a fleet is under load and its
// agents change. It checks that agents continue, that they receive the changes, that
// no budget is exceeded, and that everything is recorded exactly once.
func TestFailures(t *testing.T) {
	s := scenarioFromEnv(t, 100)
	s.replicas = 2
	f := newFleet(t, s)
	p := f.platform

	first, second := p.servers[0], p.servers[1]
	restart := func(t *testing.T) { first.start(t); p.awaitServers(t) }
	failures := []failure{
		{name: "The controller is down", duration: 15 * time.Second,
			begin: func(*testing.T) { p.controller.kill() },
			end:   func(t *testing.T) { p.controller.start(t) }},
		{name: "A server replica is replaced", duration: 15 * time.Second,
			begin: func(*testing.T) {
				p.service.setBackends(second.address)
				first.stop()
			},
			end: restart},
		{name: "A server replica crashes", duration: 15 * time.Second,
			begin: func(*testing.T) {
				first.kill()
				// The Service forwards connections to the replica until it is not ready.
				time.Sleep(5 * time.Second)
				p.service.setBackends(second.address)
			},
			end: restart},
		{name: "The node of a server replica is lost", duration: 30 * time.Second,
			begin: func(*testing.T) {
				p.service.lose(first.address)
				p.databases[0].lose(p.databaseHost)
				time.Sleep(40 * time.Second)
				p.service.setBackends(second.address)
			},
			end: func(t *testing.T) {
				first.kill()
				p.service.restore(first.address)
				p.databases[0].restore(p.databaseHost)
				restart(t)
			}},
		{name: "All server replicas are down", duration: 45 * time.Second, interrupts: true,
			begin: func(*testing.T) {
				p.service.setBackends()
				first.kill()
				second.kill()
			},
			end: func(t *testing.T) {
				second.start(t)
				restart(t)
			}},
		{name: "The database is down", duration: 45 * time.Second, interrupts: true,
			begin: func(*testing.T) {
				for _, r := range p.databases {
					r.setBackends()
				}
			},
			end: func(*testing.T) {
				for _, r := range p.databases {
					r.setBackends(p.databaseHost)
				}
			}},
		{name: "The node of the database is lost", duration: 45 * time.Second, interrupts: true,
			begin: func(*testing.T) {
				for _, r := range p.databases {
					r.lose(p.databaseHost)
				}
			},
			end: func(*testing.T) {
				for _, r := range p.databases {
					r.restore(p.databaseHost)
				}
			}},
	}

	f.create(t)
	limited := &kapv1beta1.AgentBudget{ObjectMeta: metav1.ObjectMeta{Name: "limited", Namespace: f.namespaceOf(0)},
		Spec: kapv1beta1.AgentBudgetSpec{Period: kapv1beta1.BudgetPeriodMonthly,
			Limit: kapv1beta1.BudgetLimit{Cost: ptr.To(kapv1beta1.Money(strconv.FormatFloat(limitedCost/1e6, 'f', -1, 64)))}}}
	if err := p.client.Create(context.Background(), limited); err != nil {
		t.Fatal(err)
	}
	f.startPods(t)
	stopSidecars := f.connect(t)
	stopLoad := f.work()
	// The first runs start, and budgets are leased.
	time.Sleep(10 * time.Second)
	for i := range failures {
		f.suffer(t, &failures[i])
	}
	stopLoad()
	f.awaitRecorded(t, 2*time.Minute)
	stopSidecars()
	f.verify(t)

	var cost int64
	for _, s := range f.sidecars[:min(agentsPerNamespace, f.agents)] {
		cost += s.cost.Load()
	}
	// A call is admitted before its cost is known, so that each agent may exceed its
	// part of the budget by one call.
	if most := int64(limitedCost + min(agentsPerNamespace, f.agents)*costMicros); cost < limitedCost*9/10 || cost > most {
		t.Errorf("the agents with a budget of %d spent %d, want at most %d", limitedCost, cost, most)
	}
	f.report.add("Budget", fmt.Sprintf("Spent of a budget of $%d that the agents exhausted", limitedCost/1_000_000), fmt.Sprintf("$%.4f", float64(cost)/1e6))
}

// suffer interrupts a part of the platform, and measures what agents notice.
func (f *fleet) suffer(t *testing.T, failure *failure) {
	t.Logf("%s", failure.name)
	// The agents of the first namespace exhaust one of their budgets.
	unlimited := f.sidecars[min(agentsPerNamespace, f.agents):]
	denied := func() (n int64) {
		for _, s := range unlimited {
			n += s.denied.Load()
		}
		return n
	}
	before, calls := denied(), f.totals.calls.Load()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var delays []time.Duration
	var changes sync.WaitGroup
	marker := "failure-" + strconv.FormatInt(time.Now().Unix(), 10)
	changes.Go(func() {
		// Each agent changes once: a sidecar that was not reached between two changes
		// receives only the second one.
		for _, i := range rand.Perm(f.agents) {
			if ctx.Err() != nil {
				return
			}
			changes.Go(func() {
				d, err := f.change(context.Background(), i, marker)
				if err != nil {
					t.Errorf("%s: %v", failure.name, err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				delays = append(delays, d)
			})
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	})
	failure.begin(t)
	time.Sleep(failure.duration)
	failure.end(t)
	ended, emitted := time.Now(), f.totals.steps.Load()
	cancel()
	changes.Wait()
	eventually(t, 3*time.Minute, "the steps of the time without the part to be recorded", func() error {
		if recorded := f.recorded(t); recorded < emitted {
			return fmt.Errorf("%d of %d steps are recorded", recorded, emitted)
		}
		return nil
	})
	caughtUp := time.Since(ended)
	n := denied() - before
	if n > 0 && !failure.interrupts {
		t.Errorf("%s: budgets denied %d calls", failure.name, n)
	}
	f.report.latencies(failure.name, "Time from a change to its sidecar", delays)
	f.report.add(failure.name, "Calls that budgets denied", fmt.Sprintf("%d of %d", n, f.totals.calls.Load()-calls+n))
	f.report.add(failure.name, "Time until all steps were recorded afterwards", seconds(caughtUp))
	// The next failure affects a platform that works, with sidecars at both replicas.
	f.platform.service.reconnect()
	time.Sleep(10 * time.Second)
}

// stop ends the process as the kubelet does. Windows has no such signal.
func (p *process) stop() {
	if runtime.GOOS == "windows" || p.cmd.Process.Signal(os.Signal(syscall.SIGTERM)) != nil {
		p.kill()
		return
	}
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
	}
	p.kill()
}
