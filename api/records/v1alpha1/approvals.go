package v1alpha1

import (
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// ApprovalState is the state of an approval request.
type ApprovalState string

// Approval states. Pending is the only state that changes: to Approved or
// Denied by a reviewer, to Expired when the timeout passes, and to Canceled
// when the run is stopped or the agent can no longer issue requests.
const (
	ApprovalPending  ApprovalState = "Pending"
	ApprovalApproved ApprovalState = "Approved"
	ApprovalDenied   ApprovalState = "Denied"
	ApprovalExpired  ApprovalState = "Expired"
	ApprovalCanceled ApprovalState = "Canceled"
)

// Approval is a tool call that a RequireApproval rule holds until a reviewer
// decides it. Its name is the approval ID; its labels carry the agent.
type Approval struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   ApprovalSpec   `json:"spec"`
	Status ApprovalStatus `json:"status"`
}

// ApprovalSpec describes the held tool call.
type ApprovalSpec struct {
	Agent string `json:"agent"`
	// Run is the run of the tool call; empty for a request outside any run.
	Run string `json:"run,omitempty"`
	// User is the user that the run acts for, if it has one.
	User *event.User `json:"user,omitempty"`
	// Pod is the pod that issued the tool call.
	Pod        string `json:"pod,omitempty"`
	ToolServer string `json:"toolServer"`
	Tool       string `json:"tool"`
	// Arguments are the arguments of the tool call. They are recorded
	// regardless of the agent's payload capture mode, since reviewers decide
	// on them, and omitted if they exceed 64 KiB.
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// ArgumentsOmitted reports that the arguments were too large to record.
	ArgumentsOmitted bool `json:"argumentsOmitted,omitempty"`
	// Rules are the RequireApproval rules that matched the tool call.
	Rules []ApprovalRule `json:"rules"`
	// Timeout is how long the call waits for a decision, and how long an
	// approved call may be executed after the approval.
	Timeout metav1.Duration `json:"timeout"`
}

// ApprovalRule is a RequireApproval rule that matched a held tool call.
type ApprovalRule struct {
	// Policy is the name of the AgentPolicy in the approval's namespace.
	Policy  string `json:"policy"`
	Rule    string `json:"rule"`
	Message string `json:"message,omitempty"`
	// Reviewers restricts who may decide; a reviewer must match an entry of
	// every rule that lists reviewers.
	Reviewers []kapv1alpha1.Reviewer `json:"reviewers,omitempty"`
}

// ApprovalStatus is the decision on a held tool call.
type ApprovalStatus struct {
	State ApprovalState `json:"state"`
	// ExpiresAt is when a pending call expires, or when an approved call can
	// no longer be executed.
	ExpiresAt metav1.Time `json:"expiresAt"`
	// Reviewer is the user who approved or denied the call.
	Reviewer string `json:"reviewer,omitempty"`
	// Reason explains the decision.
	Reason    string       `json:"reason,omitempty"`
	DecidedAt *metav1.Time `json:"decidedAt,omitempty"`
	// UsedAt is when the approved call was executed. An approval is used at
	// most once.
	UsedAt *metav1.Time `json:"usedAt,omitempty"`
}

// ApprovalList is a page of approvals, most recently requested first.
type ApprovalList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []Approval `json:"items"`
}
