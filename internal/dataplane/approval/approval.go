// Package approval defines the messages that sidecars and the server
// exchange about tool calls held for the decision of a reviewer.
package approval

import (
	"encoding/json"
	"time"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// Path is the path of the server's approval endpoints:
//
//	POST Path                   request the approval of a tool call
//	GET  Path/{id}?wait=<d>     read an approval, waiting up to d for a decision
//	POST Path/{id}/use          mark an approved call as executed
//	POST Path/{id}/cancel       cancel a pending approval
const Path = "/v1/sidecar/approvals"

// Request asks for the approval of a tool call. A request for a call that
// already has an approval in effect returns that approval.
type Request struct {
	// Run is the run of the call; empty for a request outside any run.
	Run string `json:"run,omitempty"`
	// User is the user that the run acts for, if it has one.
	User       *event.User     `json:"user,omitempty"`
	ToolServer string          `json:"toolServer"`
	Tool       string          `json:"tool"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	// Rules are the RequireApproval rules that matched the call.
	Rules []policy.RuleRef `json:"rules"`
}

// Status is the state of an approval.
type Status struct {
	ID    string                        `json:"id"`
	State recordsv1alpha1.ApprovalState `json:"state"`
	// ExpiresAt is when a pending approval expires, or when an approved
	// call can no longer be executed.
	ExpiresAt time.Time `json:"expiresAt"`
	Reviewer  string    `json:"reviewer,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	// Used reports that the approved call was executed.
	Used bool `json:"used,omitempty"`
}

// CancelRequest is the body of a cancellation.
type CancelRequest struct {
	Reason string `json:"reason"`
}
