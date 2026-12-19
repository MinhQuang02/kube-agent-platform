package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// Step is a recorded step of an agent: a governed request, the end of a run,
// or a runtime event observed in one of its pods. Its name is the step ID,
// its creation timestamp the step's time, and it carries the agent in the
// kap.dev/agent label.
type Step struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// Step is the recorded step, with the fields of the sidecar's step events
	// or of runtime events.
	Step event.Step `json:"step"`
}

// StepList is a page of steps, most recent first.
type StepList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []Step `json:"items"`
}
