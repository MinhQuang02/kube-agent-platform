package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/duration"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// StepStore lists recorded steps.
type StepStore interface {
	ListSteps(ctx context.Context, q store.StepQuery) (store.StepPage, error)
}

const (
	resourceSteps    = "steps"
	subresourceSteps = "steps"
)

// Field selectors of steps.
const (
	fieldStepNamespace = "metadata.namespace"
	fieldStepRun       = "step.runID"
	fieldStepPod       = "step.pod"
	fieldStepKind      = "step.kind"
	fieldStepAllowed   = "step.decision.allowed"
)

// maxTableTarget keeps long command lines from widening tables.
const maxTableTarget = 60

func (a *RecordsAPI) listSteps(w http.ResponseWriter, r *http.Request) {
	ns, agent := r.PathValue("namespace"), r.PathValue("agent")
	q := r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching steps is not supported")
		return
	}
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceSteps}
	if agent != "" {
		attrs = authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceAgents, Subresource: subresourceSteps, Name: agent}
	}
	if !a.authorize(w, r, attrs) || unavailable(w, a.Steps != nil) {
		return
	}
	query, empty, err := a.stepQuery(ns, agent, q)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
		return
	}
	list := recordsv1alpha1.StepList{
		TypeMeta: metav1.TypeMeta{Kind: "StepList", APIVersion: recordsv1alpha1.GroupVersion.String()},
		Items:    []recordsv1alpha1.Step{},
	}
	if !empty {
		page, err := a.Steps.ListSteps(r.Context(), query)
		switch {
		case errors.Is(err, store.ErrInvalidCursor):
			writeStatus(w, http.StatusGone, metav1.StatusReasonExpired, "the continue token is invalid; restart the list")
			return
		case err != nil:
			a.log().Error("listing steps failed", "namespace", ns, "error", err)
			writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "steps could not be read")
			return
		}
		list.Continue = page.Next
		for i := range page.Steps {
			list.Items = append(list.Items, toStep(&page.Steps[i]))
		}
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, stepTable(version, list.Items, list.Continue, a.now()))
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// stepQuery converts the parameters of a list request. It reports a query
// that selects nothing as empty.
func (a *RecordsAPI) stepQuery(ns, agent string, q url.Values) (store.StepQuery, bool, error) {
	query := store.StepQuery{Namespace: ns, Agent: agent, Cursor: q.Get("continue"), Limit: store.MaxPageSize}
	empty := false
	if v := q.Get("labelSelector"); v != "" {
		selected, err := agentFromSelector(v)
		if err != nil {
			return query, false, err
		}
		if agent != "" && selected != "" && selected != agent {
			empty = true
		} else if selected != "" {
			query.Agent = selected
		}
	}
	sel, err := fields.ParseSelector(q.Get("fieldSelector"))
	if err != nil {
		return query, false, fmt.Errorf("invalid field selector: %w", err)
	}
	for _, req := range sel.Requirements() {
		if req.Operator != selection.Equals && req.Operator != selection.DoubleEquals {
			return query, false, fmt.Errorf("field selector %q: only = and == are supported", req.Field)
		}
		switch req.Field {
		case fieldStepNamespace:
			if query.Namespace != "" && query.Namespace != req.Value {
				empty = true
			}
			query.Namespace = req.Value
		case fieldStepRun:
			query.RunID = req.Value
		case fieldStepPod:
			query.Pod = req.Value
		case fieldStepKind:
			query.Kind = req.Value
		case fieldStepAllowed:
			allowed, err := strconv.ParseBool(req.Value)
			if err != nil {
				return query, false, fmt.Errorf("field selector %s must be true or false", fieldStepAllowed)
			}
			query.Allowed = &allowed
		default:
			return query, false, fmt.Errorf("field selector %q is not supported; use %s, %s, %s, %s or %s", req.Field,
				fieldStepNamespace, fieldStepRun, fieldStepPod, fieldStepKind, fieldStepAllowed)
		}
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return query, false, errors.New("limit must be a non-negative integer")
		}
		if n > 0 {
			query.Limit = min(n, store.MaxPageSize)
		}
	}
	if v := q.Get("since"); v != "" {
		since, err := a.parseSince(v)
		if err != nil {
			return query, false, err
		}
		query.Since = since
	}
	return query, empty, nil
}

// parseSince parses an RFC 3339 time or a positive duration before now.
func (a *RecordsAPI) parseSince(v string) (time.Time, error) {
	if since, err := time.Parse(time.RFC3339, v); err == nil {
		return since, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return time.Time{}, errors.New("since must be an RFC 3339 time or a positive duration")
	}
	return a.now().Add(-d), nil
}

func toStep(st *event.Step) recordsv1alpha1.Step {
	return recordsv1alpha1.Step{
		TypeMeta: metav1.TypeMeta{Kind: "Step", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              st.ID,
			Namespace:         st.Namespace,
			CreationTimestamp: metav1.NewTime(st.Time),
			Labels:            map[string]string{recordsv1alpha1.AgentLabel: st.Agent},
		},
		Step: *st,
	}
}

func stepTable(version string, steps []recordsv1alpha1.Step, cont string, now time.Time) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ListMeta: metav1.ListMeta{Continue: cont},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name", Description: "The step ID."},
			{Name: "Agent", Type: "string", Description: "The agent of the step."},
			{Name: "Kind", Type: "string", Description: "ModelCall, ToolCall, AgentCall, Egress, RunEnded, or a runtime event: ProcessExec, NetworkConnect, FileAccess."},
			{Name: "Target", Type: "string", Description: "The model, tool, agent, host, program or file the step acted on."},
			{Name: "Decision", Type: "string", Description: "allowed, denied with the deciding layer, or observed for runtime events."},
			{Name: "Run", Type: "string", Description: "The run of the step."},
			{Name: "Pod", Type: "string", Description: "The pod of the step.", Priority: 1},
			{Name: "Age", Type: "string", Description: "Time since the step."},
		},
		Rows: []metav1.TableRow{},
	}
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	for i := range steps {
		st := &steps[i]
		meta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: st.ObjectMeta,
		})
		target := []rune(st.Step.Target())
		if len(target) > maxTableTarget {
			target = append(target[:maxTableTarget-1], '…')
		}
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{
				st.Name, st.Step.Agent, string(st.Step.Kind), dash(string(target)), dash(st.Step.Outcome()),
				dash(st.Step.RunID), dash(st.Step.Pod), duration.HumanDuration(max(now.Sub(st.Step.Time), 0)),
			},
			Object: runtime.RawExtension{Raw: meta},
		})
	}
	return t
}
