package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/duration"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const (
	resourceAnomalies = "anomalies"

	fieldAnomalyType = "type"
	fieldAnomalyRun  = "run"
)

// AnomalyStore reads anomalies.
type AnomalyStore interface {
	GetAnomaly(ctx context.Context, namespace, id string) (*store.Anomaly, error)
	ListAnomalies(ctx context.Context, q store.AnomalyQuery) (store.AnomalyPage, error)
}

// registerAnomalies adds the routes of anomalies:
//
//	GET /anomalies                                list anomalies (all namespaces)
//	GET /namespaces/{namespace}/anomalies         list anomalies
//	GET /namespaces/{namespace}/anomalies/{name}  get anomalies
func (a *RecordsAPI) registerAnomalies(mux *http.ServeMux) {
	p := RecordsPrefix
	mux.HandleFunc("GET "+p+"/"+resourceAnomalies, a.listAnomalies)
	mux.HandleFunc("GET "+p+"/namespaces/{namespace}/"+resourceAnomalies, a.listAnomalies)
	mux.HandleFunc("GET "+p+"/namespaces/{namespace}/"+resourceAnomalies+"/{name}", a.getAnomaly)
}

func (a *RecordsAPI) listAnomalies(w http.ResponseWriter, r *http.Request) {
	ns, q := r.PathValue("namespace"), r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching anomalies is not supported")
		return
	}
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceAnomalies}) ||
		unavailable(w, a.Anomalies != nil) {
		return
	}
	query, err := a.anomalyQuery(ns, q)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
		return
	}
	page, err := a.Anomalies.ListAnomalies(r.Context(), query)
	switch {
	case errors.Is(err, store.ErrInvalidCursor):
		writeStatus(w, http.StatusGone, metav1.StatusReasonExpired, "the continue token is invalid; restart the list")
		return
	case err != nil:
		a.log().Error("listing anomalies failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "anomalies could not be read")
		return
	}
	list := recordsv1alpha1.AnomalyList{
		TypeMeta: metav1.TypeMeta{Kind: "AnomalyList", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ListMeta: metav1.ListMeta{Continue: page.Next},
		Items:    make([]recordsv1alpha1.Anomaly, 0, len(page.Anomalies)),
	}
	for i := range page.Anomalies {
		list.Items = append(list.Items, toAnomaly(&page.Anomalies[i]))
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, anomalyTable(version, list.Items, list.Continue, a.now()))
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// anomalyQuery converts the parameters of a list request.
func (a *RecordsAPI) anomalyQuery(ns string, q url.Values) (store.AnomalyQuery, error) {
	query := store.AnomalyQuery{Namespace: ns, Cursor: q.Get("continue"), Limit: store.MaxPageSize}
	var err error
	if v := q.Get("labelSelector"); v != "" {
		if query.Agent, err = agentFromSelector(v); err != nil {
			return query, err
		}
	}
	sel, err := fields.ParseSelector(q.Get("fieldSelector"))
	if err != nil {
		return query, fmt.Errorf("invalid field selector: %w", err)
	}
	for _, req := range sel.Requirements() {
		if req.Operator != selection.Equals && req.Operator != selection.DoubleEquals {
			return query, fmt.Errorf("field selector %q: only = and == are supported", req.Field)
		}
		switch req.Field {
		case fieldAnomalyType:
			query.Type = recordsv1alpha1.AnomalyType(req.Value)
			if query.Type != recordsv1alpha1.AnomalyNewAccess && query.Type != recordsv1alpha1.AnomalyRunOutlier {
				return query, fmt.Errorf("unknown anomaly type %q", req.Value)
			}
		case fieldAnomalyRun:
			query.Run = req.Value
		default:
			return query, fmt.Errorf("unsupported field selector %q: %s and %s are supported", req.Field, fieldAnomalyType, fieldAnomalyRun)
		}
	}
	if v := q.Get("since"); v != "" {
		if query.Since, err = a.parseSince(v); err != nil {
			return query, err
		}
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return query, errors.New("limit must be a non-negative integer")
		}
		if n > 0 {
			query.Limit = min(n, store.MaxPageSize)
		}
	}
	return query, nil
}

func (a *RecordsAPI) getAnomaly(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceAnomalies, Name: name}) ||
		unavailable(w, a.Anomalies != nil) {
		return
	}
	found, err := a.Anomalies.GetAnomaly(r.Context(), ns, name)
	switch {
	case errors.Is(err, store.ErrAnomalyNotFound):
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("%s.%s %q not found", resourceAnomalies, recordsv1alpha1.GroupVersion.Group, name))
		return
	case err != nil:
		a.log().Error("reading an anomaly failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the anomaly could not be read")
		return
	}
	obj := toAnomaly(found)
	if version, ok := tableVersion(r); ok {
		writeTable(w, anomalyTable(version, []recordsv1alpha1.Anomaly{obj}, "", a.now()))
		return
	}
	writeJSON(w, http.StatusOK, obj)
}

func toAnomaly(a *store.Anomaly) recordsv1alpha1.Anomaly {
	return recordsv1alpha1.Anomaly{
		TypeMeta: metav1.TypeMeta{Kind: "Anomaly", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              a.ID,
			Namespace:         a.Namespace,
			CreationTimestamp: metav1.NewTime(a.Time),
			Labels:            map[string]string{recordsv1alpha1.AgentLabel: a.Agent},
		},
		Agent:   a.Agent,
		Run:     a.Run,
		Type:    a.Type,
		Message: anomalyMessage(a),
		Access:  a.Access,
		Metric:  a.Metric,
	}
}

// anomalyMessage describes an anomaly for people.
func anomalyMessage(a *store.Anomaly) string {
	switch {
	case a.Access != nil:
		what := "use of"
		switch a.Access.Kind {
		case "Agent":
			what = "call to"
		case "Host":
			what = "connection to"
		case "Program":
			what = "execution of"
		case "File":
			what = "access to"
		}
		return fmt.Sprintf("First %s %s %s in the agent's recent history", what, strings.ToLower(a.Access.Kind), a.Access.Target)
	case a.Metric != nil:
		m := a.Metric
		label, format := metricFormat(m.Name)
		if m.Percentile95 <= 0 {
			return fmt.Sprintf("%s: %s, while the 95th percentile of the agent's last %d runs is %s",
				label, format(m.Value), m.Runs, format(m.Percentile95))
		}
		return fmt.Sprintf("%s: %s, %.1f times the 95th percentile of the agent's last %d runs (%s)",
			label, format(m.Value), float64(m.Value)/float64(m.Percentile95), m.Runs, format(m.Percentile95))
	}
	return ""
}

// metricFormat returns the label and the formatter of a total of a run.
func metricFormat(name string) (string, func(int64) string) {
	count := func(v int64) string { return strconv.FormatInt(v, 10) }
	switch name {
	case "costMicros":
		return "Cost", func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/1e6) }
	case "durationMs":
		return "Duration", func(v int64) string {
			return (time.Duration(v) * time.Millisecond).Round(time.Second).String()
		}
	case "tokens":
		return "Tokens", count
	case "modelCalls":
		return "Model calls", count
	case "toolCalls":
		return "Tool calls", count
	case "agentCalls":
		return "Calls to agents", count
	case "egressConnections":
		return "Egress connections", count
	case "denials":
		return "Denials", count
	}
	return name, count
}

func anomalyTable(version string, items []recordsv1alpha1.Anomaly, cont string, now time.Time) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ListMeta: metav1.ListMeta{Continue: cont},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name", Description: "The anomaly ID."},
			{Name: "Agent", Type: "string", Description: "The agent that deviated from its recent history."},
			{Name: "Type", Type: "string", Description: "NewAccess or RunOutlier."},
			{Name: "Message", Type: "string", Description: "What deviated."},
			{Name: "Age", Type: "string", Description: "Time since the anomaly occurred."},
			{Name: "Run", Type: "string", Priority: 1, Description: "The run in which it occurred."},
		},
		Rows: []metav1.TableRow{},
	}
	for i := range items {
		an := &items[i]
		meta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: an.ObjectMeta,
		})
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{an.Name, an.Agent, string(an.Type), an.Message,
				duration.HumanDuration(now.Sub(an.CreationTimestamp.Time)), an.Run},
			Object: runtime.RawExtension{Raw: meta},
		})
	}
	return t
}
