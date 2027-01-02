package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	kjson "sigs.k8s.io/json"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/simulation"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const resourceSimulations = "policysimulations"

const (
	// maxSimulatedSteps bounds the requests that a simulation evaluates.
	maxSimulatedSteps = 100_000
	// maxSimulatedRules is the number of rules that an AgentPolicy may have.
	maxSimulatedRules       = 128
	defaultSimulationPeriod = 24 * time.Hour
	// simulationTimeout is less than the time that API servers wait for an
	// aggregated API.
	simulationTimeout = 45 * time.Second
)

// ReplayStore reads recorded requests in the order in which they were made.
type ReplayStore interface {
	ReplayPeriod(ctx context.Context, q store.ReplayQuery) (store.ReplayPeriod, error)
	Replay(ctx context.Context, q store.ReplayQuery, from time.Time, fn func(*event.Step) error) error
}

// Simulations evaluates policies against recorded requests.
type Simulations struct {
	store    ReplayStore
	compiler *policy.Compiler
	// slots limits how many simulations run at the same time, since each keeps a
	// connection to the database and a processor busy.
	slots   chan struct{}
	timeout time.Duration
}

// NewSimulations returns simulations of the requests in a store.
func NewSimulations(s ReplayStore) (*Simulations, error) {
	c, err := policy.NewCompiler()
	if err != nil {
		return nil, err
	}
	return &Simulations{store: s, compiler: c.ForPreview(), slots: make(chan struct{}, 1), timeout: simulationTimeout}, nil
}

// registerSimulations adds the route of policy simulations:
//
//	POST /namespaces/{namespace}/policysimulations  create policysimulations, and list steps
func (a *RecordsAPI) registerSimulations(mux *http.ServeMux) {
	handleRecords(mux, "POST", "/namespaces/{namespace}/"+resourceSimulations, a.simulatePolicy)
}

func (a *RecordsAPI) simulatePolicy(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	// Conditions can test any part of a request, so a simulation tells as much about
	// the recorded steps as reading them.
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "create", Resource: resourceSimulations}) ||
		!a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceSteps}) ||
		unavailable(w, a.Simulations != nil) {
		return
	}
	sim, err := decodeSimulation(r.Body)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid policy simulation: "+err.Error())
		return
	}
	if sim.Namespace != "" && sim.Namespace != ns {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "metadata.namespace does not match the namespace of the request")
		return
	}
	compiled, err := a.Simulations.compile(ns, &sim.Spec)
	if err != nil {
		writeStatus(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), a.Simulations.timeout)
	defer cancel()
	status, err := a.runSimulation(ctx, ns, &sim.Spec, compiled)
	switch {
	case errors.Is(err, errSimulationsBusy):
		w.Header().Set("Retry-After", "10")
		writeStatus(w, http.StatusTooManyRequests, metav1.StatusReasonTooManyRequests, err.Error())
		return
	case err != nil && ctx.Err() != nil && r.Context().Err() == nil:
		writeStatus(w, http.StatusGatewayTimeout, metav1.StatusReasonTimeout,
			"the simulation took too long; select a shorter period or a single agent")
		return
	case err != nil:
		a.log().Error("simulating a policy failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the recorded steps could not be evaluated")
		return
	}
	sim.TypeMeta = metav1.TypeMeta{Kind: "PolicySimulation", APIVersion: recordsv1beta1.GroupVersion.String()}
	sim.Namespace = ns
	sim.Status = status
	writeRecord(w, r, http.StatusCreated, sim)
}

// decodeSimulation rejects fields that do not exist: a rule whose match is misspelled
// would otherwise apply to every request.
func decodeSimulation(body io.Reader) (*recordsv1beta1.PolicySimulation, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return nil, err
	}
	sim := &recordsv1beta1.PolicySimulation{}
	strict, err := kjson.UnmarshalStrict(raw, sim)
	if err != nil {
		return nil, err
	}
	return sim, errors.Join(strict...)
}

// compile validates what the API server validates for an AgentPolicy and compiles the
// policy.
func (s *Simulations) compile(ns string, spec *recordsv1beta1.PolicySimulationSpec) (*policy.CompiledPolicy, error) {
	var errs []error
	invalid := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if spec.PolicyName != "" {
		if msgs := validation.IsDNS1123Subdomain(spec.PolicyName); len(msgs) > 0 {
			invalid("spec.policyName: %s", strings.Join(msgs, "; "))
		}
	}
	if spec.Period != nil && spec.Period.Duration <= 0 {
		invalid("spec.period must be positive")
	}
	rules := spec.Policy.Rules
	if len(rules) == 0 || len(rules) > maxSimulatedRules {
		invalid("spec.policy.rules must have between 1 and %d items", maxSimulatedRules)
	}
	names := map[string]bool{}
	for i := range rules {
		r := &rules[i]
		if msgs := validation.IsDNS1123Label(r.Name); len(msgs) > 0 {
			invalid("spec.policy.rules[%d].name: %s", i, strings.Join(msgs, "; "))
		}
		if names[r.Name] {
			invalid("spec.policy.rules[%d].name: %q is not unique", i, r.Name)
		}
		names[r.Name] = true
		switch r.Action {
		case kapv1beta1.RuleActionDeny, kapv1beta1.RuleActionAudit, kapv1beta1.RuleActionRequireApproval:
		default:
			invalid("spec.policy.rules[%d].action: unknown action %q", i, r.Action)
		}
		for _, o := range r.Match.Operations {
			switch o {
			case kapv1beta1.OperationModelCall, kapv1beta1.OperationToolCall, kapv1beta1.OperationAgentCall, kapv1beta1.OperationEgress:
			default:
				invalid("spec.policy.rules[%d].match.operations: unknown operation %q", i, o)
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	p := &kapv1beta1.AgentPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: spec.PolicyName}, Spec: *spec.Policy.DeepCopy()}
	p.Spec.Mode = kapv1beta1.PolicyModeEnforce
	return s.compiler.Compile(p)
}

var errSimulationsBusy = errors.New("another simulation is running; try again later")

func (a *RecordsAPI) runSimulation(ctx context.Context, ns string, spec *recordsv1beta1.PolicySimulationSpec,
	compiled *policy.CompiledPolicy) (*recordsv1beta1.PolicySimulationStatus, error) {
	select {
	case a.Simulations.slots <- struct{}{}:
		defer func() { <-a.Simulations.slots }()
	case <-time.After(a.Simulations.timeout / 4):
		return nil, errSimulationsBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	all, err := a.sortedAgents(ctx, ns, labels.Everything())
	if err != nil {
		return nil, err
	}
	agents := map[string]map[string]string{}
	q := store.ReplayQuery{Namespace: ns, Until: a.now(), MaxSteps: maxSimulatedSteps}
	for i := range all {
		if compiled.Selects(all[i].Labels) && (spec.Agent == "" || spec.Agent == all[i].Name) {
			agents[all[i].Name] = all[i].Labels
			q.Agents = append(q.Agents, all[i].Name)
		}
	}
	period := defaultSimulationPeriod
	if spec.Period != nil {
		period = spec.Period.Duration
	}
	q.Since = q.Until.Add(-period)

	sim := simulation.New(compiled, agents)
	replayed := store.ReplayPeriod{From: q.Since}
	if len(agents) > 0 {
		if replayed, err = a.Simulations.store.ReplayPeriod(ctx, q); err != nil {
			return nil, err
		}
		sim.StartedEarlier(replayed.Earlier)
		if err := a.Simulations.store.Replay(ctx, q, replayed.From, sim.Add); err != nil {
			return nil, err
		}
	}
	status := sim.Result()
	status.From, status.To, status.Truncated = replayed.From, q.Until, replayed.Truncated
	return status, nil
}
