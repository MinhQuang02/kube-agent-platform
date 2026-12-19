package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// RunsSubresource is the subresource of agents that authorizes access to
// their recorded runs. RBAC rules grant it like any other subresource, for
// example resources: ["agents/runs"] with the verbs get and list.
const RunsSubresource = "runs"

// RunStore reads recorded runs.
type RunStore interface {
	ListRuns(ctx context.Context, q store.RunQuery) (store.RunPage, error)
	GetRun(ctx context.Context, namespace, agent, id string) (*store.Run, error)
	Steps(ctx context.Context, r *store.Run, limit int) ([]event.Step, error)
}

// RunsHandler serves the recorded runs of agents to users:
//
//	GET /v1/namespaces/{namespace}/runs?agent=&since=&limit=&cursor=
//	GET /v1/namespaces/{namespace}/agents/{agent}/runs/{run}?limit=
//
// Listing requires the list verb and reading a run the get verb on the
// agents/runs subresource in the namespace.
type RunsHandler struct {
	Users  *UserAuthenticator
	Access *AccessAuthorizer
	// Store is nil if run recording is not configured.
	Store  RunStore
	Logger *slog.Logger
}

// Register adds the handler's routes to mux.
func (h *RunsHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/namespaces/{namespace}/runs", h.list)
	mux.HandleFunc("GET /v1/namespaces/{namespace}/agents/{agent}/runs/{run}", h.get)
}

type apiError struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, apiError{Error: msg})
}

func (h *RunsHandler) log() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

// authorize authenticates the request and checks access to the runs of an
// agent, or of all agents if agent is empty. It writes the error response and
// returns false if access is not granted.
func (h *RunsHandler) authorize(w http.ResponseWriter, r *http.Request, verb, namespace, agent string) bool {
	if h.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "run recording is not configured on this server")
		return false
	}
	return authorizeAgentAccess(w, r, h.Users, h.Access, h.log(), verb, RunsSubresource, namespace, agent)
}

// authorizeAgentAccess authenticates the request and checks access to a
// subresource of an agent, or of all agents in the namespace if agent is
// empty. It writes the error response and returns false if access is not
// granted.
func authorizeAgentAccess(w http.ResponseWriter, r *http.Request, users *UserAuthenticator, access *AccessAuthorizer,
	log *slog.Logger, verb, subresource, namespace, agent string) bool {
	if msgs := validation.IsDNS1123Label(namespace); len(msgs) > 0 {
		writeError(w, http.StatusBadRequest, "invalid namespace: "+strings.Join(msgs, "; "))
		return false
	}
	if agent != "" {
		if msgs := validation.IsDNS1123Subdomain(agent); len(msgs) > 0 {
			writeError(w, http.StatusBadRequest, "invalid agent name: "+strings.Join(msgs, "; "))
			return false
		}
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		token = ""
	}
	user, err := users.Authenticate(r.Context(), token)
	if err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			writeError(w, http.StatusUnauthorized, err.Error())
		} else {
			log.Error("authenticating API request failed", "error", err)
			writeError(w, http.StatusServiceUnavailable, "the request could not be authenticated")
		}
		return false
	}
	attrs := authorizationv1.ResourceAttributes{
		Namespace:   namespace,
		Verb:        verb,
		Group:       kapv1alpha1.GroupVersion.Group,
		Version:     kapv1alpha1.GroupVersion.Version,
		Resource:    "agents",
		Subresource: subresource,
		Name:        agent,
	}
	allowed, err := access.Allowed(r.Context(), user, attrs)
	if err != nil {
		log.Error("authorizing API request failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "the request could not be authorized")
		return false
	}
	if !allowed {
		target := "agents/" + subresource
		if agent != "" {
			target = "agents/" + agent + "/" + subresource
		}
		writeError(w, http.StatusForbidden, "user "+user.Name+" cannot "+verb+" "+target+" in namespace "+namespace)
		return false
	}
	return true
}

func (h *RunsHandler) list(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	q := r.URL.Query()
	if !h.authorize(w, r, "list", ns, "") {
		return
	}
	query := store.RunQuery{Namespace: ns, Agent: q.Get("agent"), Cursor: q.Get("cursor")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > store.MaxPageSize {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(store.MaxPageSize))
			return
		}
		query.Limit = n
	}
	if v := q.Get("since"); v != "" {
		since, err := time.Parse(time.RFC3339, v)
		if err != nil {
			d, derr := time.ParseDuration(v)
			if derr != nil || d <= 0 {
				writeError(w, http.StatusBadRequest, "since must be an RFC 3339 time or a positive duration")
				return
			}
			since = time.Now().Add(-d)
		}
		query.Since = since
	}
	page, err := h.Store.ListRuns(r.Context(), query)
	switch {
	case errors.Is(err, store.ErrInvalidCursor):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		h.log().Error("listing runs failed", "namespace", ns, "error", err)
		writeError(w, http.StatusServiceUnavailable, "runs could not be read")
	default:
		writeJSON(w, http.StatusOK, page)
	}
}

// RunDetail is a run with its steps.
type RunDetail struct {
	Run   *store.Run   `json:"run"`
	Steps []event.Step `json:"steps"`
}

func (h *RunsHandler) get(w http.ResponseWriter, r *http.Request) {
	ns, agent, id := r.PathValue("namespace"), r.PathValue("agent"), r.PathValue("run")
	if !h.authorize(w, r, "get", ns, agent) {
		return
	}
	limit := store.MaxPageSize
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > store.MaxPageSize {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(store.MaxPageSize))
			return
		}
		limit = n
	}
	run, err := h.Store.GetRun(r.Context(), ns, agent, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run "+id+" of agent "+agent+" is not recorded")
		return
	}
	if err != nil {
		h.log().Error("reading run failed", "namespace", ns, "agent", agent, "run", id, "error", err)
		writeError(w, http.StatusServiceUnavailable, "the run could not be read")
		return
	}
	steps, err := h.Store.Steps(r.Context(), run, limit)
	if err != nil {
		h.log().Error("reading steps failed", "namespace", ns, "agent", agent, "run", id, "error", err)
		writeError(w, http.StatusServiceUnavailable, "the steps of the run could not be read")
		return
	}
	writeJSON(w, http.StatusOK, RunDetail{Run: run, Steps: steps})
}
