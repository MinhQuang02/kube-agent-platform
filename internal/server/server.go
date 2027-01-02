package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// +kubebuilder:rbac:groups=kap.dev,resources=agents;agentrevisions;agentpolicies;agentbudgets;modelproviders;toolservers;identityproviders,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=agentbudgets/status,verbs=get;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agents,verbs=patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups=authentication.k8s.io,resources=tokenreviews,verbs=create
// +kubebuilder:rbac:groups=authorization.k8s.io,resources=subjectaccessreviews,verbs=create

// Options configure the server.
type Options struct {
	// Address is the address of the HTTPS listener.
	Address  string
	CertFile string
	KeyFile  string
	// Audience is the audience that sidecar tokens must be issued for.
	Audience string
	// MaxWait caps the long-polling duration of configuration requests.
	MaxWait time.Duration
	// SecretTTL is how long credentials are cached; configurations are
	// rebuilt at this interval to pick up rotated credentials.
	SecretTTL time.Duration
	// Recorder receives the step events reported by sidecars. Event reports
	// are rejected if it is nil.
	Recorder Recorder
	// Runs and Steps serve recorded runs and steps to users; nil if recording
	// is not configured.
	Runs  RunStore
	Steps StepStore
	// Ledger allocates budget leases; nil if the server has no database, in
	// which case enforced budgets block model calls.
	Ledger Ledger
	// Metrics registers the server's metrics that are not derived from step
	// events, if set.
	Metrics prometheus.Registerer
	// QuarantineOnBypass quarantines agents whose sidecar detects traffic
	// around it.
	QuarantineOnBypass bool
	// Audit exports audit chains; nil if recording is not configured.
	Audit AuditStore
	// Scores records the evaluation scores of runs; nil if recording is not
	// configured.
	Scores ScoreStore
	// Revisions measures the runs of revisions for the gates of rollouts; nil if
	// recording is not configured, in which case rollouts with gates wait.
	Revisions RevisionStore
	// Approvals records approvals of held tool calls; nil if the server has
	// no database, in which case held tool calls are denied.
	Approvals ApprovalStore
	// Anomalies reads the detected anomalies; nil if recording is not
	// configured.
	Anomalies AnomalyStore
	// Fleet reads the recent activity of agents, and AccessUse their use of
	// models, tools and hosts; nil if recording is not configured.
	Fleet     FleetStore
	AccessUse AccessStore
	// Replay reads the recorded requests that policies are simulated with; nil if
	// recording is not configured.
	Replay ReplayStore
	// AccessPeriod is the observation period of access graphs.
	AccessPeriod time.Duration
	// Checkpoints signs audit checkpoints if set, with the key in the audit
	// key Secret of Namespace.
	Checkpoints interface {
		Checkpoint(ctx context.Context, sign store.Signer) (int, error)
	}
	CheckpointInterval time.Duration
	// Namespace is the platform's namespace.
	Namespace string
	// Issuer is the issuer of agent identity tokens: the URL at which tool
	// servers reach the server. Identity tokens are not issued if it is empty.
	Issuer string
	// NodeAgent is the service account of node agents, which may report
	// runtime events. Runtime events are not accepted if it is empty.
	NodeAgent types.NamespacedName
	// AccessReviews authorizes users of the records API, which is served
	// only if it is set.
	AccessReviews AccessReviewer
	Logger        *slog.Logger
}

// Setup registers the server with a manager whose cache holds platform
// resources and governed pods. It returns a check that reports readiness once
// the caches are synced.
func Setup(mgr ctrl.Manager, reviews TokenReviewer, o Options) (func(*http.Request) error, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.SecretTTL <= 0 {
		o.SecretTTL = time.Minute
	}
	notifier := &Notifier{}
	for _, obj := range []client.Object{&kapv1beta1.Agent{}, &kapv1beta1.AgentPolicy{}, &kapv1beta1.AgentBudget{},
		&kapv1beta1.ModelProvider{}, &kapv1beta1.ToolServer{}, &kapv1beta1.IdentityProvider{}, &kapv1beta1.AgentRevision{},
		&kapv1beta1.AgentTask{}} {
		informer, err := mgr.GetCache().GetInformer(context.Background(), obj)
		if err != nil {
			return nil, fmt.Errorf("creating informer: %w", err)
		}
		if _, err := informer.AddEventHandler(notifier.handler()); err != nil {
			return nil, fmt.Errorf("watching changes: %w", err)
		}
	}

	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &kapv1beta1.AgentTask{}, indexTaskRun, taskRun); err != nil {
		return nil, fmt.Errorf("indexing tasks: %w", err)
	}

	// The access graphs of the records API read RBAC objects; their informers
	// start with the manager rather than on the first request.
	for _, obj := range []client.Object{&rbacv1.Role{}, &rbacv1.ClusterRole{}, &rbacv1.RoleBinding{}, &rbacv1.ClusterRoleBinding{}} {
		if _, err := mgr.GetCache().GetInformer(context.Background(), obj); err != nil {
			return nil, fmt.Errorf("creating informer: %w", err)
		}
	}

	auth := &TokenReviewAuthenticator{Reviews: reviews, Audience: o.Audience}
	pods := &PodVerifier{Reader: mgr.GetClient(), APIReader: mgr.GetAPIReader()}
	mux := http.NewServeMux()
	mux.Handle(ConfigPath, &ConfigHandler{
		Auth:     auth,
		Builder:  &BundleBuilder{Reader: mgr.GetClient(), Secrets: mgr.GetAPIReader(), SecretTTL: o.SecretTTL},
		Notifier: notifier,
		Pods:     pods,
		MaxWait:  o.MaxWait,
		Logger:   o.Logger,
	})
	mux.Handle(task.ServerPath, &TasksHandler{Auth: auth, Pods: pods, Reader: mgr.GetClient(), Notifier: notifier,
		MaxWait: o.MaxWait, Logger: o.Logger})
	var scores *Scores
	if o.Scores != nil {
		scores = &Scores{Store: o.Scores}
		if o.Metrics != nil {
			scores.RegisterMetrics(o.Metrics)
		}
	}
	var approvals *Approvals
	if o.Approvals != nil {
		notifier := &ApprovalNotifier{Reader: mgr.GetClient(), Secrets: mgr.GetAPIReader(), Logger: o.Logger}
		approvals = &Approvals{Store: o.Approvals, Reader: mgr.GetClient(), Recorder: mgr.GetEventRecorder(FieldManager),
			Logger: o.Logger, Notifier: notifier}
		if o.Metrics != nil {
			approvals.RegisterMetrics(o.Metrics)
			notifier.RegisterMetrics(o.Metrics)
		}
		if err := mgr.Add(approvals); err != nil {
			return nil, err
		}
		if err := mgr.Add(notifier); err != nil {
			return nil, err
		}
		handler := approvals.SidecarHandler(auth, pods)
		mux.Handle(approval.Path, handler)
		mux.Handle(approval.Path+"/", handler)
	} else {
		unavailable := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "approvals are not available: the server has no database", http.StatusServiceUnavailable)
		})
		mux.Handle(approval.Path, unavailable)
		mux.Handle(approval.Path+"/", unavailable)
	}
	if o.Recorder != nil {
		recorder := Recorders{o.Recorder, &TaskUsage{Pods: mgr.GetClient(), APIReader: mgr.GetAPIReader(),
			Tasks: mgr.GetClient(), Logger: o.Logger}}
		if approvals != nil {
			recorder = append(recorder, approvals)
		}
		mux.Handle(EventsPath, &EventsHandler{Auth: auth, Pods: pods, Recorder: recorder, Logger: o.Logger})
		if o.NodeAgent.Name != "" {
			runtime := &RuntimeEventsHandler{Auth: auth, NodeAgent: o.NodeAgent, Reader: mgr.GetClient(),
				APIReader: mgr.GetAPIReader(), Recorder: o.Recorder, Logger: o.Logger}
			if o.Metrics != nil {
				runtime.RegisterMetrics(o.Metrics)
			}
			mux.Handle(RuntimeEventsPath, runtime)
		}
	}
	violations := &ViolationsHandler{Auth: auth, Pods: pods, Client: mgr.GetClient(),
		Recorder: mgr.GetEventRecorder(FieldManager), Quarantine: o.QuarantineOnBypass, Logger: o.Logger}
	if o.Metrics != nil {
		violations.RegisterMetrics(o.Metrics)
	}
	mux.Handle(ViolationsPath, violations)
	mux.Handle(LeasesPath, &LeasesHandler{Auth: auth, Pods: pods, Reader: mgr.GetClient(), Ledger: o.Ledger, Logger: o.Logger})
	if o.Issuer != "" {
		keys := &IdentityKeys{Reader: mgr.GetAPIReader(), Namespace: o.Namespace}
		mux.Handle(TokensPath, &TokensHandler{Auth: auth, Pods: pods, Reader: mgr.GetClient(), Keys: keys,
			Issuer: o.Issuer, Logger: o.Logger})
		(&IssuerHandler{Keys: keys, Issuer: o.Issuer}).Register(mux)
	}
	if o.Ledger != nil {
		status := &BudgetStatus{Client: mgr.GetClient(), Ledger: o.Ledger, Recorder: mgr.GetEventRecorder(FieldManager), Logger: o.Logger}
		if o.Metrics != nil {
			status.RegisterMetrics(o.Metrics)
		}
		if err := mgr.Add(status); err != nil {
			return nil, err
		}
	}
	rollouts := &RolloutAnalyzer{Client: mgr.GetClient(), Runs: o.Revisions, Logger: o.Logger}
	if o.Metrics != nil {
		rollouts.RegisterMetrics(o.Metrics)
	}
	if err := mgr.Add(rollouts); err != nil {
		return nil, err
	}
	if o.Checkpoints != nil {
		if err := mgr.Add(&Checkpointer{Store: o.Checkpoints, Reader: mgr.GetAPIReader(), Namespace: o.Namespace,
			Interval: o.CheckpointInterval, Logger: o.Logger}); err != nil {
			return nil, err
		}
	}
	if o.AccessReviews != nil {
		var simulations *Simulations
		if o.Replay != nil {
			var err error
			if simulations, err = NewSimulations(o.Replay); err != nil {
				return nil, err
			}
		}
		(&RecordsAPI{
			Users:        &FrontProxyAuthenticator{Reader: mgr.GetAPIReader()},
			Access:       &AccessAuthorizer{Reviews: o.AccessReviews},
			Agents:       mgr.GetClient(),
			Runs:         o.Runs,
			Steps:        o.Steps,
			Audit:        o.Audit,
			Fleet:        o.Fleet,
			AccessUse:    o.AccessUse,
			AccessPeriod: o.AccessPeriod,
			Approvals:    approvals,
			Scores:       scores,
			Anomalies:    o.Anomalies,
			Simulations:  simulations,
			Logger:       o.Logger,
		}).Register(mux)
	}
	var handler http.Handler = mux
	if o.Metrics != nil {
		handler = newRequestMetrics(o.Metrics).instrument(mux)
	}
	if err := mgr.Add(&httpsServer{opts: o, handler: handler}); err != nil {
		return nil, err
	}

	var synced atomic.Bool
	err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if !mgr.GetCache().WaitForCacheSync(ctx) {
			return nil
		}
		synced.Store(true)
		t := time.NewTicker(o.SecretTTL)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				// Secrets are not watched.
				notifier.NotifyAll()
			}
		}
	}))
	if err != nil {
		return nil, err
	}
	return func(*http.Request) error {
		if !synced.Load() {
			return errors.New("caches are not synced")
		}
		return nil
	}, nil
}

// httpsServer serves the API over TLS and reloads its certificate when the
// files change.
type httpsServer struct {
	opts    Options
	handler http.Handler
}

func (s *httpsServer) Start(ctx context.Context) error {
	watcher, err := certwatcher.New(s.opts.CertFile, s.opts.KeyFile)
	if err != nil {
		return fmt.Errorf("loading serving certificate: %w", err)
	}
	go func() {
		if err := watcher.Start(ctx); err != nil {
			s.opts.Logger.Error("watching serving certificate failed", "error", err)
		}
	}()
	l, err := net.Listen("tcp", s.opts.Address)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           limitConnectionAge(s.handler),
		ConnContext:       expireConnection(maxConnectionAge),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// The Kubernetes API server presents its front proxy certificate
		// when it proxies requests to the records API.
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: watcher.GetCertificate, ClientAuth: tls.RequestClientCert},
		HTTP2:     &http.HTTP2Config{MaxReceiveBufferPerStream: maxStreamBuffer, MaxReceiveBufferPerConnection: maxConnectionBuffer},
		ErrorLog:  slog.NewLogLogger(s.opts.Logger.Handler(), slog.LevelDebug),
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	s.opts.Logger.Info("serving", "address", l.Addr().String())
	if err := srv.ServeTLS(l, "", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
