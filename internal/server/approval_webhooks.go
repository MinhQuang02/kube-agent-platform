package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// Headers of approval notifications.
const (
	WebhookIDHeader        = "X-Kap-Webhook-Id"
	WebhookTimestampHeader = "X-Kap-Webhook-Timestamp"
	WebhookSignatureHeader = "X-Kap-Webhook-Signature"
)

const (
	notificationQueue   = 1024
	notificationWorkers = 4
	notificationTimeout = 10 * time.Second
)

// ApprovalNotification is the body of a notification posted to the webhooks
// of the rules that hold a tool call.
type ApprovalNotification struct {
	// ID identifies the notification of an approval's event; deliveries of
	// the same notification to a webhook carry the same ID.
	ID string `json:"id"`
	// Type is the reason of the event: ApprovalRequested, ApprovalApproved,
	// ApprovalDenied, ApprovalExpired or ApprovalCanceled.
	Type string    `json:"type"`
	Time time.Time `json:"time"`
	// Text describes the event for people, in the field that chat incoming
	// webhooks display.
	Text     string                   `json:"text"`
	Approval recordsv1alpha1.Approval `json:"approval"`
}

// ApprovalNotifier posts notifications of approvals to the webhooks of the
// rules that hold them. Deliveries are asynchronous and retried; a full
// queue drops notifications.
type ApprovalNotifier struct {
	// Reader reads AgentPolicies.
	Reader client.Reader
	// Secrets reads the Secrets that hold webhook URLs and signing keys.
	Secrets client.Reader
	Logger  *slog.Logger
	// Client posts notifications. It defaults to a client that does not
	// follow redirects and does not connect to loopback or link-local
	// addresses.
	Client *http.Client
	// Retries are the delays before the attempts that follow a failed one.
	Retries []time.Duration
	Now     func() time.Time

	once       sync.Once
	queue      chan notice
	deliveries *prometheus.CounterVec
}

type notice struct {
	reason   string
	approval store.Approval
}

// webhookTarget is a webhook resolved from a rule.
type webhookTarget struct {
	url              string
	signingKey       []byte
	includeArguments bool
	// source names the policy and rule for logs, which must not contain the
	// URL: webhook URLs are credentials.
	source string
}

func (n *ApprovalNotifier) init() {
	n.once.Do(func() {
		n.queue = make(chan notice, notificationQueue)
		if n.Client == nil {
			n.Client = webhookClient(blockedWebhookAddr)
		}
		if n.Retries == nil {
			n.Retries = []time.Duration{2 * time.Second, 10 * time.Second}
		}
		if n.Now == nil {
			n.Now = time.Now
		}
	})
}

// RegisterMetrics registers the metrics of notifications.
func (n *ApprovalNotifier) RegisterMetrics(reg prometheus.Registerer) {
	n.deliveries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kap_approval_notifications_total",
		Help: "Notifications of approvals to webhooks, by result: delivered, failed or dropped.",
	}, []string{"result"})
	// The series start at zero, so that the first failure is an increase.
	for _, result := range []string{"delivered", "failed", "dropped"} {
		n.deliveries.WithLabelValues(result)
	}
	reg.MustRegister(n.deliveries)
}

func (n *ApprovalNotifier) count(result string) {
	if n.deliveries != nil {
		n.deliveries.WithLabelValues(result).Inc()
	}
}

func (n *ApprovalNotifier) log() *slog.Logger {
	if n.Logger != nil {
		return n.Logger
	}
	return slog.Default()
}

// Notify queues the notification of an approval's event. It does not block.
func (n *ApprovalNotifier) Notify(reason string, ap *store.Approval) {
	if n == nil {
		return
	}
	n.init()
	select {
	case n.queue <- notice{reason: reason, approval: *ap}:
	default:
		n.count("dropped")
		n.log().Error("dropped an approval notification: the queue is full",
			"namespace", ap.Namespace, "approval", ap.ID, "type", reason)
	}
}

// Start delivers queued notifications until ctx ends.
func (n *ApprovalNotifier) Start(ctx context.Context) error {
	n.init()
	var wg sync.WaitGroup
	for range notificationWorkers {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case nt := <-n.queue:
					n.deliver(ctx, nt)
				}
			}
		})
	}
	wg.Wait()
	return nil
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: each replica
// delivers the notifications of the events it records.
func (n *ApprovalNotifier) NeedLeaderElection() bool { return false }

func (n *ApprovalNotifier) deliver(ctx context.Context, nt notice) {
	targets := n.targets(ctx, &nt.approval)
	if len(targets) == 0 {
		return
	}
	now := n.Now()
	for _, t := range targets {
		body, err := json.Marshal(n.notification(nt, now, t.includeArguments))
		if err != nil {
			n.log().Error("encoding an approval notification failed", "error", err)
			return
		}
		id := nt.approval.ID + "." + nt.reason
		if err := n.post(ctx, t, id, body); err != nil {
			n.count("failed")
			n.log().Error("delivering an approval notification failed", "namespace", nt.approval.Namespace,
				"approval", nt.approval.ID, "type", nt.reason, "webhook", t.source, "error", err)
			continue
		}
		n.count("delivered")
	}
}

// targets resolves the webhooks of the rules that hold an approval. Rules
// that name the same URL are notified once, with arguments only if all of
// them include arguments.
func (n *ApprovalNotifier) targets(ctx context.Context, ap *store.Approval) []webhookTarget {
	var targets []webhookTarget
	index := map[string]int{}
	policies := map[string]*kapv1alpha1.AgentPolicy{}
	for _, r := range ap.Rules {
		p, ok := policies[r.Policy]
		if !ok {
			p = &kapv1alpha1.AgentPolicy{}
			if err := n.Reader.Get(ctx, types.NamespacedName{Namespace: ap.Namespace, Name: r.Policy}, p); err != nil {
				p = nil
			}
			policies[r.Policy] = p
		}
		if p == nil {
			continue
		}
		for i := range p.Spec.Rules {
			rule := &p.Spec.Rules[i]
			if rule.Name != r.Rule || rule.Approval == nil {
				continue
			}
			for j, w := range rule.Approval.Webhooks {
				source := fmt.Sprintf("%s/%s webhook %d", r.Policy, r.Rule, j)
				t, err := n.resolve(ctx, ap.Namespace, &w)
				if err != nil {
					n.count("failed")
					n.log().Error("resolving an approval webhook failed", "namespace", ap.Namespace,
						"approval", ap.ID, "webhook", source, "error", err)
					continue
				}
				t.source = source
				if k, ok := index[t.url]; ok {
					targets[k].includeArguments = targets[k].includeArguments && t.includeArguments
					continue
				}
				index[t.url] = len(targets)
				targets = append(targets, t)
			}
		}
	}
	return targets
}

func (n *ApprovalNotifier) resolve(ctx context.Context, namespace string, w *kapv1alpha1.ApprovalWebhook) (webhookTarget, error) {
	raw, err := n.secretValue(ctx, namespace, &w.URLSecretRef)
	if err != nil {
		return webhookTarget{}, err
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return webhookTarget{}, fmt.Errorf("key %q of the Secret %s does not hold an HTTP or HTTPS URL", w.URLSecretRef.Key, w.URLSecretRef.Name)
	}
	t := webhookTarget{url: u.String(), includeArguments: w.IncludeArguments}
	if w.SigningKeySecretRef != nil {
		if t.signingKey, err = n.secretValue(ctx, namespace, w.SigningKeySecretRef); err != nil {
			return webhookTarget{}, err
		}
	}
	return t, nil
}

func (n *ApprovalNotifier) secretValue(ctx context.Context, namespace string, ref *kapv1alpha1.SecretKeyReference) ([]byte, error) {
	s := &corev1.Secret{}
	if err := n.Secrets.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, s); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", ref.Name, err)
	}
	v, ok := s.Data[ref.Key]
	if !ok || len(v) == 0 {
		return nil, fmt.Errorf("the Secret %s has no key %q", ref.Name, ref.Key)
	}
	return v, nil
}

func (n *ApprovalNotifier) notification(nt notice, now time.Time, includeArguments bool) ApprovalNotification {
	obj := toApproval(&nt.approval)
	if !includeArguments {
		obj.Spec.Arguments = nil
	}
	return ApprovalNotification{
		ID:       nt.approval.ID + "." + nt.reason,
		Type:     nt.reason,
		Time:     now.UTC().Truncate(time.Second),
		Text:     notificationText(nt.reason, &nt.approval),
		Approval: obj,
	}
}

// notificationText describes an approval's event for people.
func notificationText(reason string, ap *store.Approval) string {
	call := fmt.Sprintf("%s/%s", ap.ToolServer, ap.Tool)
	agent := fmt.Sprintf("agent %s in namespace %s", ap.Agent, ap.Namespace)
	switch reason {
	case ReasonApprovalRequested:
		return fmt.Sprintf("Tool call %s of %s%s requires approval %s: %s. It expires at %s. Decide with "+
			"kubectl kap approve %s -n %s, or kubectl kap deny %s -n %s.",
			call, agent, runSuffix(ap.Run), ap.ID, strings.TrimSuffix(approvalMessage(ap), "."),
			ap.ExpiresAt.UTC().Format(time.RFC3339), ap.ID, ap.Namespace, ap.ID, ap.Namespace)
	case ReasonApprovalApproved:
		return fmt.Sprintf("%s approved tool call %s of %s (approval %s)%s.", ap.Reviewer, call, agent, ap.ID, reasonSuffix(ap.Reason))
	case ReasonApprovalDenied:
		return fmt.Sprintf("%s denied tool call %s of %s (approval %s)%s.", ap.Reviewer, call, agent, ap.ID, reasonSuffix(ap.Reason))
	case ReasonApprovalExpired:
		return fmt.Sprintf("Tool call %s of %s was not decided within %s and was denied (approval %s).", call, agent, ap.Timeout, ap.ID)
	default:
		return fmt.Sprintf("Approval %s of tool call %s of %s was canceled%s.", ap.ID, call, agent, reasonSuffix(ap.Reason))
	}
}

// post delivers a notification to a webhook, retrying network errors,
// responses with status 429 and server errors.
func (n *ApprovalNotifier) post(ctx context.Context, t webhookTarget, id string, body []byte) error {
	var err error
	for attempt := 0; ; attempt++ {
		var retry bool
		if retry, err = n.attempt(ctx, t, id, body); err == nil || !retry || attempt >= len(n.Retries) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(n.Retries[attempt]):
		}
	}
}

func (n *ApprovalNotifier) attempt(ctx context.Context, t webhookTarget, id string, body []byte) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, notificationTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("invalid webhook URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kap-server")
	req.Header.Set(WebhookIDHeader, id)
	if len(t.signingKey) > 0 {
		ts := strconv.FormatInt(n.Now().Unix(), 10)
		req.Header.Set(WebhookTimestampHeader, ts)
		req.Header.Set(WebhookSignatureHeader, "v1="+WebhookSignature(t.signingKey, ts, body))
	}
	resp, err := n.Client.Do(req)
	if err != nil {
		// Errors of the client quote the URL, which is a credential.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return true, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500,
		fmt.Errorf("the webhook responded with status %d", resp.StatusCode)
}

// WebhookSignature returns the hex-encoded HMAC-SHA256 of a notification:
// of its timestamp header, a period and its body.
func WebhookSignature(key []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// webhookClient returns an HTTP client that does not follow redirects and
// refuses connections to blocked addresses, so that webhook URLs cannot make
// the server reach its own or the node's local endpoints, such as cloud
// instance metadata.
func webhookClient(blocked func(netip.Addr) bool) *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if blocked(ip.Unmap()) {
				return fmt.Errorf("connections to %s are not allowed", ip)
			}
			return nil
		},
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// ec2MetadataIPv6 is the IPv6 address of the EC2 instance metadata service,
// which is not link-local.
var ec2MetadataIPv6 = netip.MustParseAddr("fd00:ec2::254")

func blockedWebhookAddr(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip == ec2MetadataIPv6
}
