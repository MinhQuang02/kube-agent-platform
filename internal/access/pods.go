package access

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/webhook"
)

// mountVerb is the verb of secrets that are mounted into pods.
const mountVerb = "mount"

// podSecrets returns the secrets mounted into the agent's containers of a pod
// spec, as volumes, environment variables or environment sources. The
// platform's injected containers are not the agent's and are skipped.
func podSecrets(spec *corev1.PodSpec, namespace, source string) []recordsv1alpha1.SecretAccess {
	var out []recordsv1alpha1.SecretAccess
	add := func(name, via string) {
		out = append(out, recordsv1alpha1.SecretAccess{
			Namespace: namespace, Name: name, Verbs: []string{mountVerb}, Via: via + " of " + source,
		})
	}
	for i := range spec.Volumes {
		v := &spec.Volumes[i]
		if v.Secret != nil {
			add(v.Secret.SecretName, "volume "+v.Name)
		}
		if v.Projected != nil {
			for _, src := range v.Projected.Sources {
				if src.Secret != nil {
					add(src.Secret.Name, "volume "+v.Name)
				}
			}
		}
	}
	containers := append(append([]corev1.Container(nil), spec.InitContainers...), spec.Containers...)
	for i := range containers {
		c := &containers[i]
		if c.Name == webhook.SidecarContainerName || c.Name == webhook.InitContainerName {
			continue
		}
		for _, e := range c.Env {
			if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
				add(e.ValueFrom.SecretKeyRef.Name, fmt.Sprintf("env %s of container %s", e.Name, c.Name))
			}
		}
		for _, e := range c.EnvFrom {
			if e.SecretRef != nil {
				add(e.SecretRef.Name, "envFrom of container "+c.Name)
			}
		}
	}
	return out
}
