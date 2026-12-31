package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

const maxNameLength = 63

// boundedName joins prefix and name, shortening the result with a hash suffix
// when it would exceed the Kubernetes name length limit.
func boundedName(prefix, name string) string {
	return boundedNameTo(maxNameLength, prefix+name)
}

func boundedNameTo(limit int, full string) string {
	if len(full) <= limit {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	suffix := hex.EncodeToString(sum[:])[:8]
	return full[:limit-len(suffix)-1] + "-" + suffix
}

// ServiceAccountName returns the name of the ServiceAccount the platform
// creates for a managed agent.
func ServiceAccountName(agent *kapv1alpha1.Agent) string {
	return boundedName("kap-agent-", agent.Name)
}

// QuarantinePolicyName returns the name of the NetworkPolicy that isolates a
// quarantined agent.
func QuarantinePolicyName(agent *kapv1alpha1.Agent) string {
	return boundedName("kap-quarantine-", agent.Name)
}

// effectiveServiceAccount returns the ServiceAccount used by managed pods and
// whether the platform owns it.
func effectiveServiceAccount(agent *kapv1alpha1.Agent) (name string, owned bool) {
	if t := agent.Spec.Workload.Template; t != nil && t.Spec.ServiceAccountName != "" {
		return t.Spec.ServiceAccountName, false
	}
	return ServiceAccountName(agent), true
}

// EffectiveServiceAccountName returns the name of the ServiceAccount that the
// pods of a managed agent run as.
func EffectiveServiceAccountName(agent *kapv1alpha1.Agent) string {
	name, _ := effectiveServiceAccount(agent)
	return name
}

func agentSelectorLabels(agent *kapv1alpha1.Agent) map[string]string {
	return map[string]string{kapv1alpha1.LabelAgent: agent.Name}
}

func objectLabels(agent *kapv1alpha1.Agent) map[string]string {
	return map[string]string{
		kapv1alpha1.LabelAgent:     agent.Name,
		kapv1alpha1.LabelManagedBy: kapv1alpha1.ManagedByValue,
	}
}

// podTemplate derives the pod template of a managed agent from its spec. The
// platform labels the pods so that they are governed by the agent, sets the
// agent identity and applies the runtime settings.
func podTemplate(agent *kapv1alpha1.Agent, extraLabels map[string]string) corev1.PodTemplateSpec {
	tpl := agent.Spec.Workload.Template.DeepCopy()
	if tpl.Labels == nil {
		tpl.Labels = map[string]string{}
	}
	maps.Copy(tpl.Labels, agentSelectorLabels(agent))
	maps.Copy(tpl.Labels, extraLabels)
	sa, _ := effectiveServiceAccount(agent)
	tpl.Spec.ServiceAccountName = sa
	if rt := agent.Spec.Runtime; rt != nil && rt.RuntimeClassName != nil {
		tpl.Spec.RuntimeClassName = ptr.To(*rt.RuntimeClassName)
	}
	return *tpl
}

// runPodTemplate is a pod template for pods that run to completion.
func runPodTemplate(agent *kapv1alpha1.Agent, extraLabels map[string]string) corev1.PodTemplateSpec {
	tpl := podTemplate(agent, extraLabels)
	if tpl.Spec.RestartPolicy == "" || tpl.Spec.RestartPolicy == corev1.RestartPolicyAlways {
		tpl.Spec.RestartPolicy = corev1.RestartPolicyNever
	}
	return tpl
}

func maxDurationSeconds(agent *kapv1alpha1.Agent) *int64 {
	if l := agent.Spec.Limits; l != nil && l.MaxDuration != nil && l.MaxDuration.Seconds() >= 1 {
		return ptr.To(int64(l.MaxDuration.Seconds()))
	}
	return nil
}

func desiredServiceAccount(agent *kapv1alpha1.Agent) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      ServiceAccountName(agent),
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
	}
}

func desiredDeployment(agent *kapv1alpha1.Agent) *appsv1.Deployment {
	replicas := ptr.Deref(agent.Spec.Replicas, 1)
	if agent.Spec.Suspend {
		replicas = 0
	}
	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      agent.Name,
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(replicas),
			Selector: &metav1.LabelSelector{MatchLabels: agentSelectorLabels(agent)},
			Template: podTemplate(agent, nil),
		},
	}
}

func desiredCronJob(agent *kapv1alpha1.Agent) *batchv1.CronJob {
	s := agent.Spec.Schedule
	policy := s.ConcurrencyPolicy
	if policy == "" {
		policy = batchv1.ForbidConcurrent
	}
	return &batchv1.CronJob{
		TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      agent.Name,
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
		Spec: batchv1.CronJobSpec{
			Schedule:          s.Cron,
			TimeZone:          s.TimeZone,
			ConcurrencyPolicy: policy,
			Suspend:           ptr.To(agent.Spec.Suspend),
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: objectLabels(agent)},
				Spec: batchv1.JobSpec{
					// A failed run is not retried in place: a retry is a new run.
					BackoffLimit:          ptr.To[int32](0),
					ActiveDeadlineSeconds: maxDurationSeconds(agent),
					Template:              runPodTemplate(agent, nil),
				},
			},
		},
	}
}

func desiredTaskJob(agent *kapv1alpha1.Agent, task *kapv1alpha1.AgentTask) *batchv1.Job {
	taskLabels := map[string]string{kapv1alpha1.LabelAgentTask: task.Name}
	podLabels := maps.Clone(taskLabels)
	if rev := task.Status.Revision; rev != "" {
		podLabels[kapv1alpha1.LabelRevision] = rev
	}
	tpl := runPodTemplate(agent, podLabels)
	inputEnv := corev1.EnvVar{Name: kapv1alpha1.EnvTaskInput, Value: task.Spec.Input}
	for i := range tpl.Spec.Containers {
		tpl.Spec.Containers[i].Env = append(tpl.Spec.Containers[i].Env, inputEnv)
	}
	labels := objectLabels(agent)
	maps.Copy(labels, taskLabels)
	return &batchv1.Job{
		TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      task.Name,
			Namespace: task.Namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To[int32](0),
			ActiveDeadlineSeconds:   maxDurationSeconds(agent),
			TTLSecondsAfterFinished: task.Spec.TTLSecondsAfterFinished,
			Template:                tpl,
		},
	}
}

func desiredQuarantinePolicy(agent *kapv1alpha1.Agent) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      QuarantinePolicyName(agent),
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: agentSelectorLabels(agent)},
			// Selecting both policy types without any rule denies all traffic,
			// including DNS, so that a quarantined agent cannot communicate at all.
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
		},
	}
}
