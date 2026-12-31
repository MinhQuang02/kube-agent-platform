package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RunScore is the evaluation of a run in one respect, such as helpfulness or
// accuracy, by a person or an evaluation tool.
type RunScore struct {
	metav1.TypeMeta `json:",inline"`

	// Name identifies what the score measures. A run has one score of each
	// name: recording a score again replaces it.
	Name string `json:"name"`
	// Value is between 0, the worst, and 1, the best.
	Value float64 `json:"value"`
	// Comment explains the score.
	Comment string `json:"comment,omitempty"`
	// Scorer is the authenticated user who recorded the score, and Time when.
	// The server sets both.
	Scorer string    `json:"scorer,omitempty"`
	Time   time.Time `json:"time,omitzero"`
}
