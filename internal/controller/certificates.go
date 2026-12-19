package controller

import (
	"context"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
)

// +kubebuilder:rbac:groups="",namespace=kap-system,resources=secrets,verbs=get;create;update

// CertificateRotator keeps the platform's certificates valid. It runs on the
// leader only and checks the certificates at start and then periodically.
type CertificateRotator struct {
	Certs    *certs.Manager
	Interval time.Duration
}

// Start implements manager.Runnable.
func (r *CertificateRotator) Start(ctx context.Context) error {
	log := ctrl.LoggerFrom(ctx).WithName("certificates")
	interval := r.Interval
	if interval <= 0 {
		interval = 12 * time.Hour
	}
	retry := 10 * time.Second
	for {
		next := interval
		if _, err := r.Certs.Ensure(ctx); err != nil {
			log.Error(err, "ensuring certificates failed")
			next = retry
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(next):
		}
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (r *CertificateRotator) NeedLeaderElection() bool { return true }

// ServiceDNSNames returns the DNS names of a Service.
func ServiceDNSNames(service, namespace string) []string {
	return []string{
		service + "." + namespace + ".svc",
		service + "." + namespace + ".svc.cluster.local",
	}
}
