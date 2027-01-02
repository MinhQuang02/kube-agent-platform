package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const resourceActivity = "activityintervals"

// The longest periods that can be divided into hours and days.
const (
	maxHourlyPeriod = 31 * 24 * time.Hour
	maxDailyPeriod  = 366 * 24 * time.Hour
)

// registerActivity adds the routes of activity intervals:
//
//	GET /activityintervals                         list activityintervals (all namespaces)
//	GET /namespaces/{namespace}/activityintervals  list activityintervals
func (a *RecordsAPI) registerActivity(mux *http.ServeMux) {
	handleRecords(mux, "GET", "/"+resourceActivity, a.listActivity)
	handleRecords(mux, "GET", "/namespaces/{namespace}/"+resourceActivity, a.listActivity)
}

func (a *RecordsAPI) listActivity(w http.ResponseWriter, r *http.Request) {
	ns, q := r.PathValue("namespace"), r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching activity intervals is not supported")
		return
	}
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceActivity}) ||
		unavailable(w, a.Fleet != nil) {
		return
	}
	query, err := a.activityQuery(ns, q)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
		return
	}
	intervals, err := a.Fleet.ActivityIntervals(r.Context(), query)
	switch {
	case errors.Is(err, store.ErrTimeZone):
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, fmt.Sprintf("the database does not know the time zone %q", query.Location))
		return
	case err != nil:
		a.log().Error("listing activity failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "activity could not be read")
		return
	}
	list := recordsv1beta1.ActivityIntervalList{
		TypeMeta: metav1.TypeMeta{Kind: "ActivityIntervalList", APIVersion: recordsv1beta1.GroupVersion.String()},
		Items:    make([]recordsv1beta1.ActivityInterval, 0, len(intervals)),
	}
	for i := range intervals {
		list.Items = append(list.Items, toActivityInterval(&intervals[i], &query))
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, activityTable(version, list.Items))
		return
	}
	writeRecord(w, r, http.StatusOK, list)
}

// activityQuery converts the parameters of a list request. By default, it selects the
// hours of the last day.
func (a *RecordsAPI) activityQuery(ns string, q url.Values) (store.ActivityQuery, error) {
	query := store.ActivityQuery{Namespace: ns, Location: time.UTC, Since: a.now().Add(-24 * time.Hour)}
	var err error
	if q.Get("fieldSelector") != "" {
		return query, errors.New("field selectors are not supported")
	}
	if v := q.Get("labelSelector"); v != "" {
		if query.Agent, err = agentFromSelector(v); err != nil {
			return query, err
		}
	}
	longest := maxHourlyPeriod
	switch v := q.Get("interval"); v {
	case "", recordsv1beta1.IntervalHour:
	case recordsv1beta1.IntervalDay:
		query.Daily, longest = true, maxDailyPeriod
	default:
		return query, fmt.Errorf("unknown interval %q: use %s or %s", v, recordsv1beta1.IntervalHour, recordsv1beta1.IntervalDay)
	}
	if v := q.Get("timeZone"); v != "" {
		// Local is the time zone of this process, which means nothing to clients.
		if query.Location, err = time.LoadLocation(v); err != nil || v == "Local" {
			return query, fmt.Errorf("unknown time zone %q: use a name such as Europe/Berlin", v)
		}
	}
	if v := q.Get("since"); v != "" {
		if query.Since, err = a.parseSince(v); err != nil {
			return query, err
		}
	}
	// The margin allows for a day that is longer because of daylight saving time.
	if a.now().Sub(query.Since) > longest+time.Hour {
		return query, fmt.Errorf("since must be within the last %d days for this interval", int(longest.Hours()/24))
	}
	return query, nil
}

func toActivityInterval(i *store.ActivityInterval, q *store.ActivityQuery) recordsv1beta1.ActivityInterval {
	start := i.Start.In(q.Location)
	end := start.Add(time.Hour)
	if q.Daily {
		end = start.AddDate(0, 0, 1)
	}
	out := recordsv1beta1.ActivityInterval{
		TypeMeta: metav1.TypeMeta{Kind: "ActivityInterval", APIVersion: recordsv1beta1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              strings.ToLower(start.UTC().Format("20060102T150405Z")),
			Namespace:         i.Namespace,
			CreationTimestamp: metav1.NewTime(start),
		},
		Agent:    q.Agent,
		Start:    start,
		End:      end,
		Activity: toActivity(i.Activity),
	}
	if q.Agent != "" {
		out.Labels = map[string]string{recordsv1beta1.AgentLabel: q.Agent}
	}
	return out
}

func activityTable(version string, items []recordsv1beta1.ActivityInterval) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Start", Type: "string", Format: "name", Description: "The start of the interval."},
			{Name: "Runs", Type: "integer", Description: "Runs that ended in the interval."},
			{Name: "Steps", Type: "integer", Description: "Requests of the agents in the interval."},
			{Name: "Denials", Type: "integer", Description: "Requests that were denied."},
			{Name: "Tokens", Type: "integer", Description: "Input and output tokens of model calls."},
			{Name: "Cost", Type: "string", Description: "Cost of model calls, in US dollars."},
		},
		Rows: []metav1.TableRow{},
	}
	for i := range items {
		it := &items[i]
		meta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: it.ObjectMeta,
		})
		act := &it.Activity
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{it.Start.Format(time.RFC3339), act.RunsEnded, act.Steps, act.Denials, act.InputTokens + act.OutputTokens,
				"$" + money.Micros(act.CostMicros).String()},
			Object: runtime.RawExtension{Raw: meta},
		})
	}
	return t
}
