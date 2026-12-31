package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const (
	subresourceScores = "scores"
	// maxScoreComment bounds the comment of a score.
	maxScoreComment = 1 << 10
)

// ScoreStore records the evaluation scores of runs.
type ScoreStore interface {
	GetRun(ctx context.Context, namespace, agent, id string) (*store.Run, error)
	ScoreRun(ctx context.Context, namespace, agent, id, name string, score store.Score) (*store.Run, error)
}

// Scores records evaluation scores and reports them in metrics.
type Scores struct {
	Store ScoreStore

	values *prometheus.HistogramVec
}

// RegisterMetrics registers the metrics of scores.
func (s *Scores) RegisterMetrics(reg prometheus.Registerer) {
	s.values = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kap_run_score",
		Help:    "Evaluation scores recorded for runs, from 0 to 1, by agent and score.",
		Buckets: []float64{0, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1},
	}, []string{"namespace", "agent", "score"})
	reg.MustRegister(s.values)
}

func (a *RecordsAPI) registerScores(mux *http.ServeMux) {
	mux.HandleFunc("POST "+RecordsPrefix+"/namespaces/{namespace}/runs/{run}/"+subresourceScores, a.scoreRun)
}

func (a *RecordsAPI) scoreRun(w http.ResponseWriter, r *http.Request) {
	ns, id := r.PathValue("namespace"), r.PathValue("run")
	user, ok := a.authorizeUser(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "create", Resource: resourceRuns,
		Subresource: subresourceScores, Name: id})
	if !ok || unavailable(w, a.Scores != nil) {
		return
	}
	var body struct {
		recordsv1alpha1.RunScore
		// Value distinguishes a missing value from the worst score.
		Value *float64 `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid score: "+err.Error())
		return
	}
	invalid := ""
	switch msgs := validation.IsDNS1123Label(body.Name); {
	case len(msgs) > 0:
		invalid = "name: " + strings.Join(msgs, "; ")
	case body.Value == nil:
		invalid = "value is required"
	case *body.Value < 0 || *body.Value > 1:
		invalid = "value must be between 0 and 1"
	case len(body.Comment) > maxScoreComment:
		invalid = fmt.Sprintf("comment is limited to %d bytes", maxScoreComment)
	}
	if invalid != "" {
		writeStatus(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, invalid)
		return
	}

	ctx := r.Context()
	run, err := a.Scores.Store.GetRun(ctx, ns, "", id)
	if err != nil {
		a.scoreFailed(w, ns, id, err)
		return
	}
	self, err := a.runsAs(ctx, ns, run.Agent, user.Name)
	if err != nil {
		a.scoreFailed(w, ns, id, err)
		return
	}
	if self {
		writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden,
			fmt.Sprintf("runs.%s %q is forbidden: the agent's service account cannot score its own runs", recordsv1alpha1.GroupVersion.Group, id))
		return
	}
	scored, err := a.Scores.Store.ScoreRun(ctx, ns, run.Agent, id, body.Name,
		store.Score{Value: *body.Value, Comment: body.Comment, Scorer: user.Name})
	if err != nil {
		a.scoreFailed(w, ns, id, err)
		return
	}
	if a.Scores.values != nil {
		a.Scores.values.WithLabelValues(ns, run.Agent, body.Name).Observe(*body.Value)
	}
	for _, s := range toScores(scored.Scores) {
		if s.Name == body.Name {
			s.TypeMeta = metav1.TypeMeta{Kind: "RunScore", APIVersion: recordsv1alpha1.GroupVersion.String()}
			writeJSON(w, http.StatusCreated, s)
			return
		}
	}
}

func (a *RecordsAPI) scoreFailed(w http.ResponseWriter, ns, id string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("runs.%s %q not found", recordsv1alpha1.GroupVersion.Group, id))
	case errors.Is(err, store.ErrTooManyScores):
		writeStatus(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, fmt.Sprintf("a run has at most %d scores", store.MaxRunScores))
	default:
		a.log().Error("scoring a run failed", "namespace", ns, "run", id, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the score could not be recorded")
	}
}

// runsAs reports whether the user is a service account of the agent's pods.
func (a *RecordsAPI) runsAs(ctx context.Context, namespace, name, user string) (bool, error) {
	account, ok := strings.CutPrefix(user, "system:serviceaccount:"+namespace+":")
	if !ok {
		return false, nil
	}
	agent := &kapv1alpha1.Agent{}
	err := a.Agents.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, agent)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	if err == nil && agent.Spec.Workload.Template != nil && account == controller.EffectiveServiceAccountName(agent) {
		return true, nil
	}
	pods := &corev1.PodList{}
	if err := a.Agents.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels{kapv1alpha1.LabelAgent: name}); err != nil {
		return false, err
	}
	return slices.ContainsFunc(pods.Items, func(p corev1.Pod) bool { return p.Spec.ServiceAccountName == account }), nil
}

// toScores returns the scores of a run by name.
func toScores(scores map[string]store.Score) []recordsv1alpha1.RunScore {
	if len(scores) == 0 {
		return nil
	}
	out := make([]recordsv1alpha1.RunScore, 0, len(scores))
	for _, name := range slices.Sorted(maps.Keys(scores)) {
		s := scores[name]
		out = append(out, recordsv1alpha1.RunScore{Name: name, Value: s.Value, Comment: s.Comment, Scorer: s.Scorer, Time: s.Time})
	}
	return out
}
