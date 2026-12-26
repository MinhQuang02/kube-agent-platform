package proxy

import (
	"net/http"
	"strings"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// AuthorizeEgress decides whether the agent may connect to host and port, and
// emits an egress step. The header of a plain HTTP request, if available,
// attributes the connection to a run; TLS connections and other protocols are
// attributed by mode and active inbound request only.
func (p *Proxy) AuthorizeEgress(h http.Header, host string, port int) event.Decision {
	start := p.now()
	s := p.cfg.Load()
	if s == nil {
		return event.Decision{Source: policy.SourceAgentState, Reason: "the data plane is not configured yet"}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	step := p.newStep(s, event.KindEgress, start)
	step.Host, step.Port = host, port

	in := policy.Input{
		Agent:   s.Agent,
		Request: policy.Request{Operation: kapv1alpha1.OperationEgress, Host: host, Port: port},
	}
	ref := p.resolveRun(h, s)
	stopReason := ""
	var rn *run.Run
	if !ref.ephemeral {
		rn = p.tracker.Run(ref.id)
		step.RunID = ref.id
		stopReason = p.tracker.StopReason(rn)
	}
	in.Run = p.runState(rn)

	switch d, denied := p.stateDenial(s); {
	case denied:
		step.Decision = d
	case stopReason != "":
		step.Decision = event.Decision{Source: policy.SourceLimit, Reason: "run " + ref.id + " was stopped: " + stopReason}
	default:
		step.Decision = event.FromPolicy(policy.Authorize(s.Capabilities, s.Policies, in))
	}
	p.emit(step, start)
	return step.Decision
}
