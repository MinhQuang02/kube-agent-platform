// Package webhook implements the admission webhooks that inject the data plane
// into agent pods and reject pods that could bypass it.
package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// Names and constants of the injected data plane.
const (
	SidecarContainerName = "kap-sidecar"
	InitContainerName    = "kap-init"
	TokenVolumeName      = "kap-token"
	xtablesVolumeName    = "kap-xtables"

	// TokenAudience is the audience of the sidecar's service account token.
	TokenAudience  = "kap-server"
	tokenMountPath = "/var/run/secrets/kap.dev"
	tokenPath      = "token"

	// ProxyUID is the user ID of the sidecar. Connections of this user are not
	// redirected, so agent containers must not run as it.
	ProxyUID int64 = 15337

	proxyPort    = 15000
	outboundPort = 15001
	inboundPort  = 15006
	adminPort    = 15020

	// ProxyURL is the address of the sidecar's explicit proxy in the pod.
	ProxyURL = "http://127.0.0.1:15000"

	// AnnotationSidecar marks pods into which the data plane was injected.
	AnnotationSidecar = "kap.dev/sidecar"
	// AnnotationExcludeInboundPorts lists inbound ports, separated by commas,
	// whose connections bypass the sidecar. Excluded requests are not
	// attributed to runs.
	AnnotationExcludeInboundPorts = "kap.dev/exclude-inbound-ports"

	// placeholderAPIKey satisfies SDKs that require an API key; the sidecar
	// replaces it with the provider's credential.
	placeholderAPIKey = "kap-managed"
)

// InjectorConfig configures the injected containers.
type InjectorConfig struct {
	SidecarImage    string
	InitImage       string
	ImagePullPolicy corev1.PullPolicy
	// ServerURL is the base URL of the platform server.
	ServerURL string
	// CA returns the PEM-encoded certificate authority of the server.
	CA func() []byte
	// ExcludeOutboundPorts and ExcludeOutboundCIDRs are destinations that
	// bypass the sidecar in every pod.
	ExcludeOutboundPorts []int
	ExcludeOutboundCIDRs []string
	LogLevel             string
}

// Injector is the mutating webhook that injects the data plane into the pods
// of agents: pods labeled with kap.dev/agent and, in namespaces that enable
// injection, pods selected by an attached agent.
type Injector struct {
	Client client.Reader
	// APIReader, if set, reads agents that Client does not find, so that the
	// pods of an agent created a moment earlier are not denied while the
	// agent is missing from Client's cache.
	APIReader client.Reader
	Config    InjectorConfig
	Decoder   admission.Decoder
}

// Handle implements admission.Handler.
func (i *Injector) Handle(ctx context.Context, req admission.Request) admission.Response {
	pod := &corev1.Pod{}
	if err := i.Decoder.Decode(req, pod); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	agent, err := i.agentFor(ctx, req.Namespace, pod)
	if err != nil {
		return admission.Denied(err.Error())
	}
	if agent == nil {
		return admission.Allowed("the pod is not governed by an agent")
	}
	env, err := i.agentEnv(ctx, agent, pod.Labels[kapv1alpha1.LabelRevision])
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	if err := i.inject(pod, agent, env); err != nil {
		return admission.Denied(err.Error())
	}
	patched, err := json.Marshal(pod)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, patched)
}

// InjectTemplate injects the data plane into the pod template of an agent, with
// the result that Handle has for a pod created from it. The webhook still handles
// these pods, so the template cannot be used to change what is injected.
func (i *Injector) InjectTemplate(ctx context.Context, agent *kapv1alpha1.Agent, tpl *corev1.PodTemplateSpec) error {
	env, err := i.agentEnv(ctx, agent, tpl.Labels[kapv1alpha1.LabelRevision])
	if err != nil {
		return err
	}
	pod := &corev1.Pod{ObjectMeta: tpl.ObjectMeta, Spec: tpl.Spec}
	if err := i.inject(pod, agent, env); err != nil {
		return err
	}
	tpl.ObjectMeta, tpl.Spec = pod.ObjectMeta, pod.Spec
	return nil
}

// agentFor returns the agent that governs a pod, or nil.
func (i *Injector) agentFor(ctx context.Context, namespace string, pod *corev1.Pod) (*kapv1alpha1.Agent, error) {
	if name := pod.Labels[kapv1alpha1.LabelAgent]; name != "" {
		agent := &kapv1alpha1.Agent{}
		key := types.NamespacedName{Namespace: namespace, Name: name}
		err := i.Client.Get(ctx, key, agent)
		if apierrors.IsNotFound(err) && i.APIReader != nil {
			err = i.APIReader.Get(ctx, key, agent)
		}
		if err != nil {
			return nil, fmt.Errorf("the pod is labeled for agent %q, which cannot be read: %w", name, err)
		}
		return agent, nil
	}
	agents := &kapv1alpha1.AgentList{}
	if err := i.Client.List(ctx, agents, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing agents: %w", err)
	}
	var matched []*kapv1alpha1.Agent
	for idx := range agents.Items {
		a := &agents.Items[idx]
		if a.Spec.Workload.Selector == nil {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(a.Spec.Workload.Selector)
		if err != nil || selector.Empty() {
			continue
		}
		if selector.Matches(labels.Set(pod.Labels)) {
			matched = append(matched, a)
		}
	}
	switch len(matched) {
	case 0:
		return nil, nil
	case 1:
		return matched[0], nil
	default:
		names := make([]string, len(matched))
		for idx, a := range matched {
			names[idx] = a.Name
		}
		sort.Strings(names)
		return nil, fmt.Errorf("the pod matches the selectors of several agents: %s", strings.Join(names, ", "))
	}
}

// agentEnv returns the environment that points agent SDKs at the sidecar, for a
// pod that runs a revision of the agent.
func (i *Injector) agentEnv(ctx context.Context, agent *kapv1alpha1.Agent, podRevision string) ([]corev1.EnvVar, error) {
	if agent.Spec.Rollout != nil && podRevision != "" {
		rev, err := i.revision(ctx, agent, podRevision)
		if err != nil {
			return nil, err
		}
		if rev != nil {
			agent = revision.Apply(agent, rev)
		}
	}
	env := []corev1.EnvVar{
		{Name: "KAP_AGENT", Value: agent.Name},
		{Name: "KAP_PROXY_URL", Value: ProxyURL},
	}
	if agent.Spec.Mode == kapv1alpha1.AgentModeTask {
		env = append(env, corev1.EnvVar{Name: kapv1alpha1.EnvTaskURL, Value: ProxyURL + task.Path})
	}
	var openAI, anthropic bool
	for _, m := range agent.Spec.Models {
		mp := &kapv1alpha1.ModelProvider{}
		if err := i.Client.Get(ctx, types.NamespacedName{Namespace: agent.Namespace, Name: m.Provider}, mp); err != nil {
			if client.IgnoreNotFound(err) != nil {
				return nil, fmt.Errorf("reading model provider %s: %w", m.Provider, err)
			}
			continue
		}
		base := ProxyURL + "/llm/" + mp.Name
		switch {
		case mp.Spec.Type == kapv1alpha1.ProviderTypeOpenAI && !openAI:
			openAI = true
			env = append(env, corev1.EnvVar{Name: "OPENAI_BASE_URL", Value: base}, corev1.EnvVar{Name: "OPENAI_API_KEY", Value: placeholderAPIKey})
		case mp.Spec.Type == kapv1alpha1.ProviderTypeAnthropic && !anthropic:
			anthropic = true
			env = append(env, corev1.EnvVar{Name: "ANTHROPIC_BASE_URL", Value: base}, corev1.EnvVar{Name: "ANTHROPIC_API_KEY", Value: placeholderAPIKey})
		}
		env = append(env, corev1.EnvVar{Name: "KAP_LLM_" + envName(mp.Name) + "_URL", Value: base})
	}
	for _, t := range agent.Spec.Tools {
		env = append(env, corev1.EnvVar{Name: "KAP_MCP_" + envName(t.Server) + "_URL", Value: ProxyURL + "/mcp/" + t.Server})
	}
	for _, a := range agent.Spec.Agents {
		env = append(env, corev1.EnvVar{Name: "KAP_A2A_" + envName(a.Agent) + "_URL", Value: ProxyURL + "/a2a/" + a.Agent})
	}
	return env, nil
}

// revision returns a revision of an agent, or nil if it does not exist.
func (i *Injector) revision(ctx context.Context, agent *kapv1alpha1.Agent, name string) (*kapv1alpha1.AgentRevision, error) {
	rev := &kapv1alpha1.AgentRevision{}
	key := types.NamespacedName{Namespace: agent.Namespace, Name: name}
	err := i.Client.Get(ctx, key, rev)
	if apierrors.IsNotFound(err) && i.APIReader != nil {
		// The revision may be newer than the cache.
		err = i.APIReader.Get(ctx, key, rev)
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading revision %s: %w", name, err)
	case rev.Spec.Agent != agent.Name:
		return nil, nil
	}
	return rev, nil
}

var nonAlnum = regexp.MustCompile(`[^A-Z0-9]+`)

func envName(name string) string {
	return strings.Trim(nonAlnum.ReplaceAllString(strings.ToUpper(name), "_"), "_")
}

// inject adds the data plane to a pod. It is idempotent: containers and
// volumes with the reserved names are replaced, so a pod cannot supply its own
// version of them.
func (i *Injector) inject(pod *corev1.Pod, agent *kapv1alpha1.Agent, env []corev1.EnvVar) error {
	inbound, err := inboundExclusions(pod)
	if err != nil {
		return err
	}
	if pod.Labels == nil {
		pod.Labels = map[string]string{}
	}
	pod.Labels[kapv1alpha1.LabelAgent] = agent.Name
	if pod.Annotations == nil {
		pod.Annotations = map[string]string{}
	}
	pod.Annotations[AnnotationSidecar] = "injected"

	sidecar := i.sidecarContainer()
	if probes := httpProbes(&pod.Spec); len(probes) > 0 {
		encoded, err := json.Marshal(probes)
		if err != nil {
			return err
		}
		sidecar.Env = append(sidecar.Env, corev1.EnvVar{Name: "KAP_PROBES", Value: string(encoded)})
	}
	initContainers := []corev1.Container{i.initContainer(inbound), sidecar}
	for idx := range pod.Spec.InitContainers {
		if c := &pod.Spec.InitContainers[idx]; c.Name != InitContainerName && c.Name != SidecarContainerName {
			initContainers = append(initContainers, *c)
		}
	}
	pod.Spec.InitContainers = initContainers
	for idx := range pod.Spec.InitContainers {
		if c := &pod.Spec.InitContainers[idx]; c.Name != InitContainerName && c.Name != SidecarContainerName {
			addEnv(c, env)
			dropRawSockets(c)
		}
	}
	for idx := range pod.Spec.Containers {
		addEnv(&pod.Spec.Containers[idx], env)
		dropRawSockets(&pod.Spec.Containers[idx])
	}

	volumes := []corev1.Volume{
		{
			Name: TokenVolumeName,
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Audience:          TokenAudience,
					ExpirationSeconds: ptr.To[int64](3600),
					Path:              tokenPath,
				}}},
			}},
		},
		{Name: xtablesVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
	}
	for idx := range pod.Spec.Volumes {
		if v := &pod.Spec.Volumes[idx]; v.Name != TokenVolumeName && v.Name != xtablesVolumeName {
			volumes = append(volumes, *v)
		}
	}
	pod.Spec.Volumes = volumes
	return nil
}

// httpProbes returns the HTTP requests that the kubelet sends to the containers
// of a pod, for probes and lifecycle hooks. The sidecar relays them even if the
// agent accepts requests of other agents only.
func httpProbes(spec *corev1.PodSpec) []proxy.Probe {
	var probes []proxy.Probe
	for _, containers := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for idx := range containers {
			c := &containers[idx]
			if c.Name == SidecarContainerName {
				continue
			}
			var actions []*corev1.HTTPGetAction
			for _, p := range []*corev1.Probe{c.StartupProbe, c.ReadinessProbe, c.LivenessProbe} {
				if p != nil {
					actions = append(actions, p.HTTPGet)
				}
			}
			if l := c.Lifecycle; l != nil {
				for _, h := range []*corev1.LifecycleHandler{l.PostStart, l.PreStop} {
					if h != nil {
						actions = append(actions, h.HTTPGet)
					}
				}
			}
			for _, a := range actions {
				// Requests over TLS are opaque to the sidecar.
				if a == nil || a.Scheme == corev1.URISchemeHTTPS {
					continue
				}
				probe := proxy.Probe{Port: containerPort(c, a.Port), Path: "/" + strings.TrimPrefix(a.Path, "/")}
				if u, err := url.Parse(probe.Path); err == nil {
					probe.Path = u.RequestURI()
				}
				if probe.Port != 0 && !slices.Contains(probes, probe) {
					probes = append(probes, probe)
				}
			}
		}
	}
	return probes
}

// containerPort resolves a port of a container by number or name, and returns 0
// if there is none.
func containerPort(c *corev1.Container, port intstr.IntOrString) int {
	if port.Type == intstr.Int {
		return port.IntValue()
	}
	for _, p := range c.Ports {
		if p.Name == port.StrVal {
			return int(p.ContainerPort)
		}
	}
	return port.IntValue()
}

// dropRawSockets drops the NET_RAW capability, which container runtimes grant
// by default: packet sockets send frames that iptables does not see.
func dropRawSockets(c *corev1.Container) {
	if dropsCapability(c, "NET_RAW") {
		return
	}
	if c.SecurityContext == nil {
		c.SecurityContext = &corev1.SecurityContext{}
	}
	if c.SecurityContext.Capabilities == nil {
		c.SecurityContext.Capabilities = &corev1.Capabilities{}
	}
	c.SecurityContext.Capabilities.Drop = append(c.SecurityContext.Capabilities.Drop, "NET_RAW")
}

// dropsCapability reports whether a container drops a capability, by name or
// with ALL.
func dropsCapability(c *corev1.Container, name corev1.Capability) bool {
	if c.SecurityContext == nil || c.SecurityContext.Capabilities == nil {
		return false
	}
	for _, d := range c.SecurityContext.Capabilities.Drop {
		d = corev1.Capability(strings.TrimPrefix(strings.ToUpper(string(d)), "CAP_"))
		if d == "ALL" || d == name {
			return true
		}
	}
	return false
}

func inboundExclusions(pod *corev1.Pod) ([]string, error) {
	ports := []string{strconv.Itoa(adminPort)}
	raw := pod.Annotations[AnnotationExcludeInboundPorts]
	for p := range strings.SplitSeq(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return nil, fmt.Errorf("annotation %s contains the invalid port %q", AnnotationExcludeInboundPorts, p)
		}
		ports = append(ports, strconv.Itoa(n))
	}
	return ports, nil
}

func addEnv(c *corev1.Container, env []corev1.EnvVar) {
	defined := map[string]bool{}
	for _, e := range c.Env {
		defined[e.Name] = true
	}
	for _, e := range env {
		if !defined[e.Name] {
			c.Env = append(c.Env, e)
		}
	}
}

func (i *Injector) initContainer(inboundExcluded []string) corev1.Container {
	args := []string{
		"--proxy-uid=" + strconv.FormatInt(ProxyUID, 10),
		"--outbound-port=" + strconv.Itoa(outboundPort),
		"--inbound-port=" + strconv.Itoa(inboundPort),
		"--exclude-inbound-ports=" + strings.Join(inboundExcluded, ","),
	}
	if len(i.Config.ExcludeOutboundPorts) > 0 {
		ports := make([]string, len(i.Config.ExcludeOutboundPorts))
		for idx, p := range i.Config.ExcludeOutboundPorts {
			ports[idx] = strconv.Itoa(p)
		}
		args = append(args, "--exclude-outbound-ports="+strings.Join(ports, ","))
	}
	if len(i.Config.ExcludeOutboundCIDRs) > 0 {
		args = append(args, "--exclude-outbound-cidrs="+strings.Join(i.Config.ExcludeOutboundCIDRs, ","))
	}
	return corev1.Container{
		Name:            InitContainerName,
		Image:           i.Config.InitImage,
		ImagePullPolicy: i.Config.ImagePullPolicy,
		Args:            args,
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:                ptr.To[int64](0),
			RunAsNonRoot:             ptr.To(false),
			AllowPrivilegeEscalation: ptr.To(false),
			ReadOnlyRootFilesystem:   ptr.To(true),
			Capabilities: &corev1.Capabilities{
				Add:  []corev1.Capability{"NET_ADMIN", "NET_RAW"},
				Drop: []corev1.Capability{"ALL"},
			},
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
		},
		VolumeMounts: []corev1.VolumeMount{{Name: xtablesVolumeName, MountPath: "/run"}},
	}
}

func (i *Injector) sidecarContainer() corev1.Container {
	var ca string
	if i.Config.CA != nil {
		ca = string(i.Config.CA())
	}
	logLevel := i.Config.LogLevel
	if logLevel == "" {
		logLevel = "info"
	}
	probe := func(path string, period, failures int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler:     corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromInt32(adminPort)}},
			PeriodSeconds:    period,
			FailureThreshold: failures,
		}
	}
	field := func(name, path string) corev1.EnvVar {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: path}}}
	}
	return corev1.Container{
		Name:            SidecarContainerName,
		Image:           i.Config.SidecarImage,
		ImagePullPolicy: i.Config.ImagePullPolicy,
		// A native sidecar starts before and stops after the agent containers.
		RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways),
		Args:          []string{"--log-level=" + logLevel},
		Env: []corev1.EnvVar{
			field("POD_NAME", "metadata.name"),
			field("POD_NAMESPACE", "metadata.namespace"),
			field("POD_UID", "metadata.uid"),
			{Name: "KAP_SERVER_URL", Value: i.Config.ServerURL},
			{Name: "KAP_SERVER_CA", Value: ca},
			{Name: "KAP_TOKEN_FILE", Value: tokenMountPath + "/" + tokenPath},
		},
		Ports: []corev1.ContainerPort{{Name: "kap-admin", ContainerPort: adminPort}},
		// Agent containers start once the sidecar enforces a configuration.
		StartupProbe:   probe("/healthz/ready", 1, 300),
		ReadinessProbe: probe("/healthz/ready", 5, 3),
		LivenessProbe:  probe("/healthz/live", 10, 3),
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:                ptr.To(ProxyUID),
			RunAsGroup:               ptr.To(ProxyUID),
			RunAsNonRoot:             ptr.To(true),
			AllowPrivilegeEscalation: ptr.To(false),
			ReadOnlyRootFilesystem:   ptr.To(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
		},
		VolumeMounts: []corev1.VolumeMount{{Name: TokenVolumeName, MountPath: tokenMountPath, ReadOnly: true}},
	}
}
