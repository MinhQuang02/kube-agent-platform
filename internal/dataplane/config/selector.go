package config

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

func metaSelector(p *kapv1beta1.AgentPolicy) (labels.Selector, error) {
	return metav1.LabelSelectorAsSelector(&p.Spec.AgentSelector)
}
