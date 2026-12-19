package config

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func metaSelector(p *kapv1alpha1.AgentPolicy) (labels.Selector, error) {
	return metav1.LabelSelectorAsSelector(&p.Spec.AgentSelector)
}
