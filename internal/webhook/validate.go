package webhook

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// forbiddenCapabilities would let a container undo the redirection, send
// traffic outside of it, or inspect the sidecar.
var forbiddenCapabilities = []corev1.Capability{"ALL", "NET_ADMIN", "NET_RAW", "SYS_ADMIN", "SYS_PTRACE", "BPF"}

// Validator is the validating webhook that rejects governed pods that could
// bypass the data plane. It runs after all mutating webhooks, so it sees the
// final pod.
type Validator struct {
	Config  InjectorConfig
	Decoder admission.Decoder
}

// Handle implements admission.Handler.
func (v *Validator) Handle(_ context.Context, req admission.Request) admission.Response {
	pod := &corev1.Pod{}
	if err := v.Decoder.Decode(req, pod); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	var problems []string
	switch {
	case req.Operation == admissionv1.Create && req.SubResource == "":
		problems = v.validatePod(pod)
	case req.Operation == admissionv1.Update && req.SubResource == "ephemeralcontainers":
		problems = v.validateEphemeral(pod)
	default:
		return admission.Allowed("")
	}
	if len(problems) > 0 {
		msg := "the pod could bypass the agent data plane:"
		for _, p := range problems {
			msg += " " + p + ";"
		}
		return admission.Denied(msg[:len(msg)-1])
	}
	return admission.Allowed("")
}

func (v *Validator) validatePod(pod *corev1.Pod) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if pod.Spec.HostNetwork {
		add("it uses the host network")
	}
	if pod.Spec.HostPID {
		add("it uses the host PID namespace")
	}
	if pod.Spec.ShareProcessNamespace != nil && *pod.Spec.ShareProcessNamespace {
		add("its containers share a process namespace")
	}

	var sidecar, initC *corev1.Container
	for idx := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[idx]
		switch c.Name {
		case SidecarContainerName:
			sidecar = c
		case InitContainerName:
			initC = c
		}
	}
	if sidecar == nil {
		add("the %s container is missing", SidecarContainerName)
	} else {
		if sidecar.Image != v.Config.SidecarImage {
			add("the %s container does not use the platform's image", SidecarContainerName)
		}
		if sidecar.RestartPolicy == nil || *sidecar.RestartPolicy != corev1.ContainerRestartPolicyAlways {
			add("the %s container is not a sidecar container", SidecarContainerName)
		}
		if uid := effectiveUID(pod, sidecar); uid == nil || *uid != ProxyUID {
			add("the %s container does not run as user %d", SidecarContainerName, ProxyUID)
		}
		if len(sidecar.Command) > 0 {
			add("the %s container overrides its command", SidecarContainerName)
		}
	}
	switch {
	case initC == nil:
		add("the %s container is missing", InitContainerName)
	case initC.Image != v.Config.InitImage:
		add("the %s container does not use the platform's image", InitContainerName)
	case len(initC.Command) > 0:
		add("the %s container overrides its command", InitContainerName)
	}

	tokenVolume := false
	for idx := range pod.Spec.Volumes {
		vol := &pod.Spec.Volumes[idx]
		if vol.Name != TokenVolumeName {
			continue
		}
		tokenVolume = vol.Projected != nil && len(vol.Projected.Sources) == 1 &&
			vol.Projected.Sources[0].ServiceAccountToken != nil &&
			vol.Projected.Sources[0].ServiceAccountToken.Audience == TokenAudience
	}
	if !tokenVolume {
		add("the %s volume is missing or altered", TokenVolumeName)
	}

	for _, c := range allContainers(pod) {
		if c.Name == SidecarContainerName || c.Name == InitContainerName {
			continue
		}
		problems = append(problems, v.containerProblems(pod, c)...)
	}
	return problems
}

func (v *Validator) validateEphemeral(pod *corev1.Pod) []string {
	var problems []string
	for idx := range pod.Spec.EphemeralContainers {
		ec := &pod.Spec.EphemeralContainers[idx]
		if ec.TargetContainerName == SidecarContainerName {
			problems = append(problems, fmt.Sprintf("ephemeral container %s targets the %s container", ec.Name, SidecarContainerName))
		}
		c := corev1.Container(ec.EphemeralContainerCommon)
		problems = append(problems, v.containerProblems(pod, &c)...)
	}
	return problems
}

// containerProblems checks a container other than the platform's.
func (v *Validator) containerProblems(pod *corev1.Pod, c *corev1.Container) []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf("container %s %s", c.Name, fmt.Sprintf(format, args...)))
	}
	if uid := effectiveUID(pod, c); uid != nil && *uid == ProxyUID {
		add("runs as the sidecar's user %d", ProxyUID)
	}
	if !dropsCapability(c, "NET_RAW") {
		add("does not drop the NET_RAW capability")
	}
	if sc := c.SecurityContext; sc != nil {
		if sc.Privileged != nil && *sc.Privileged {
			add("is privileged")
		}
		if sc.Capabilities != nil {
			for _, capability := range sc.Capabilities.Add {
				if slices.Contains(forbiddenCapabilities, capability) {
					add("adds the %s capability", capability)
				}
			}
		}
	}
	for _, m := range c.VolumeMounts {
		if m.Name == TokenVolumeName || m.Name == xtablesVolumeName {
			add("mounts the %s volume", m.Name)
		}
	}
	return problems
}

func effectiveUID(pod *corev1.Pod, c *corev1.Container) *int64 {
	if c.SecurityContext != nil && c.SecurityContext.RunAsUser != nil {
		return c.SecurityContext.RunAsUser
	}
	if pod.Spec.SecurityContext != nil {
		return pod.Spec.SecurityContext.RunAsUser
	}
	return nil
}

func allContainers(pod *corev1.Pod) []*corev1.Container {
	var out []*corev1.Container
	for idx := range pod.Spec.InitContainers {
		out = append(out, &pod.Spec.InitContainers[idx])
	}
	for idx := range pod.Spec.Containers {
		out = append(out, &pod.Spec.Containers[idx])
	}
	for idx := range pod.Spec.EphemeralContainers {
		c := corev1.Container(pod.Spec.EphemeralContainers[idx].EphemeralContainerCommon)
		out = append(out, &c)
	}
	return out
}
