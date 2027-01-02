package v1beta1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Lengths of an ActivityInterval.
const (
	IntervalHour = "Hour"
	IntervalDay  = "Day"
)

// ActivityInterval totals the recorded steps of a namespace, or of one of its
// agents, in an hour or a day. Intervals without activity do not exist.
type ActivityInterval struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// Agent is set if the list was restricted to an agent.
	Agent string `json:"agent,omitempty"`
	// Start and End delimit the interval. A day starts at midnight in the time
	// zone of the request.
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	// Activity totals the steps that were recorded from Start until before End.
	Activity Activity `json:"activity"`
}

// ActivityIntervalList lists intervals, the earliest first.
type ActivityIntervalList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []ActivityInterval `json:"items"`
}
