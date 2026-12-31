package webhook

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

var testConfig = InjectorConfig{
	SidecarImage:         "ghcr.io/minhquang02/kap-sidecar:test",
	InitImage:            "ghcr.io/minhquang02/kap-init:test",
	ImagePullPolicy:      corev1.PullIfNotPresent,
	ServerURL:            "https://kap-server.kap-system.svc",
	CA:                   func() []byte { return []byte("-----BEGIN CERTIFICATE-----\n") },
	ExcludeOutboundPorts: []int{53},
	ExcludeOutboundCIDRs: []string{"169.254.169.254/32"},
}

func scheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = kapv1alpha1.AddToScheme(s)
	return s
}

func newInjector(t *testing.T) *Injector {
	t.Helper()
	objs := []runtime.Object{
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentSpec{
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{}},
				Models:   []kapv1alpha1.ModelAccess{{Provider: "openai"}, {Provider: "azure-openai"}, {Provider: "claude"}, {Provider: "missing"}},
				Tools:    []kapv1alpha1.ToolAccess{{Server: "jira-cloud"}},
			},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helm-agent", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentSpec{Workload: kapv1alpha1.AgentWorkload{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "helm-agent"}},
			}},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "overlap-a", Namespace: "team-b"},
			Spec:       kapv1alpha1.AgentSpec{Workload: kapv1alpha1.AgentWorkload{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "x"}}}},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "overlap-b", Namespace: "team-b"},
			Spec:       kapv1alpha1.AgentSpec{Workload: kapv1alpha1.AgentWorkload{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "x"}}}},
		},
		&kapv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: "team-a"}, Spec: kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeOpenAI}},
		&kapv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "azure-openai", Namespace: "team-a"}, Spec: kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeOpenAI}},
		&kapv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "claude", Namespace: "team-a"}, Spec: kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeAnthropic}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme(t)).WithRuntimeObjects(objs...).Build()
	return &Injector{Client: c, Config: testConfig, Decoder: admission.NewDecoder(scheme(t))}
}

func request(t *testing.T, namespace string, pod *corev1.Pod, op admissionv1.Operation, sub string) admission.Request {
	t.Helper()
	raw, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace:   namespace,
		Operation:   op,
		SubResource: sub,
		Object:      runtime.RawExtension{Raw: raw},
	}}
}

// mutate runs the injector and applies its patch.
func mutate(t *testing.T, i *Injector, namespace string, pod *corev1.Pod) (*corev1.Pod, admission.Response) {
	t.Helper()
	req := request(t, namespace, pod, admissionv1.Create, "")
	resp := i.Handle(context.Background(), req)
	if !resp.Allowed || len(resp.Patches) == 0 {
		return pod, resp
	}
	ops, _ := json.Marshal(resp.Patches)
	patch, err := jsonpatchApply(req.Object.Raw, ops)
	if err != nil {
		t.Fatal(err)
	}
	out := &corev1.Pod{}
	if err := json.Unmarshal(patch, out); err != nil {
		t.Fatal(err)
	}
	return out, resp
}

func agentPod(labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "triage-", Labels: labels},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "setup", Image: "busybox"}},
			Containers: []corev1.Container{{
				Name: "agent", Image: "agent:1",
				Env: []corev1.EnvVar{{Name: "OPENAI_API_KEY", Value: "user-defined"}},
			}},
			Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
		},
	}
}

func envOf(c *corev1.Container) map[string]string {
	m := map[string]string{}
	for _, e := range c.Env {
		m[e.Name] = e.Value
	}
	return m
}

func TestInjectReadsAgentsMissingFromTheCache(t *testing.T) {
	i := newInjector(t)
	fresh := &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "fresh", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeTask}}
	pod := agentPod(map[string]string{kapv1alpha1.LabelAgent: "fresh"})
	if _, resp := mutate(t, i, "team-a", pod); resp.Allowed {
		t.Fatal("pod of an unknown agent was admitted")
	}
	i.APIReader = fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(fresh).Build()
	if mutated, resp := mutate(t, i, "team-a", pod); !resp.Allowed || mutated.Annotations[AnnotationSidecar] != "injected" {
		t.Fatalf("pod of an agent missing from the cache: allowed=%v %s", resp.Allowed, resp.Result.Message)
	}
	// Agents that do not exist are still denied.
	if _, resp := mutate(t, i, "team-a", agentPod(map[string]string{kapv1alpha1.LabelAgent: "absent"})); resp.Allowed {
		t.Error("pod of a missing agent was admitted")
	}
}

func TestInjectManagedPod(t *testing.T) {
	i := newInjector(t)
	pod, resp := mutate(t, i, "team-a", agentPod(map[string]string{kapv1alpha1.LabelAgent: "triage"}))
	if !resp.Allowed {
		t.Fatalf("denied: %s", resp.Result.Message)
	}
	if pod.Annotations[AnnotationSidecar] != "injected" {
		t.Error("pod is not annotated")
	}
	names := []string{}
	for _, c := range pod.Spec.InitContainers {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "kap-init,kap-sidecar,setup" {
		t.Errorf("init containers = %v", names)
	}

	sidecar := pod.Spec.InitContainers[1]
	if sidecar.RestartPolicy == nil || *sidecar.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Error("sidecar is not a native sidecar")
	}
	if *sidecar.SecurityContext.RunAsUser != ProxyUID || sidecar.Image != testConfig.SidecarImage {
		t.Errorf("sidecar = %+v", sidecar)
	}
	if env := envOf(&sidecar); env["KAP_SERVER_URL"] != testConfig.ServerURL || !strings.Contains(env["KAP_SERVER_CA"], "CERTIFICATE") {
		t.Errorf("sidecar env = %v", env)
	}
	initArgs := strings.Join(pod.Spec.InitContainers[0].Args, " ")
	for _, want := range []string{"--proxy-uid=15337", "--exclude-inbound-ports=15020", "--exclude-outbound-ports=53", "--exclude-outbound-cidrs=169.254.169.254/32"} {
		if !strings.Contains(initArgs, want) {
			t.Errorf("init args %q lack %q", initArgs, want)
		}
	}

	agentEnv := envOf(&pod.Spec.Containers[0])
	want := map[string]string{
		"KAP_AGENT":                "triage",
		"KAP_PROXY_URL":            ProxyURL,
		"OPENAI_BASE_URL":          ProxyURL + "/llm/openai",
		"OPENAI_API_KEY":           "user-defined",
		"ANTHROPIC_BASE_URL":       ProxyURL + "/llm/claude",
		"ANTHROPIC_API_KEY":        placeholderAPIKey,
		"KAP_LLM_AZURE_OPENAI_URL": ProxyURL + "/llm/azure-openai",
		"KAP_MCP_JIRA_CLOUD_URL":   ProxyURL + "/mcp/jira-cloud",
	}
	for k, v := range want {
		if agentEnv[k] != v {
			t.Errorf("agent env %s = %q, want %q", k, agentEnv[k], v)
		}
	}
	if _, ok := agentEnv["KAP_LLM_MISSING_URL"]; ok {
		t.Error("environment for a missing provider")
	}
	if envOf(&pod.Spec.InitContainers[2])["KAP_PROXY_URL"] != ProxyURL {
		t.Error("user init container lacks the proxy environment")
	}
	for _, c := range []*corev1.Container{&pod.Spec.Containers[0], &pod.Spec.InitContainers[2]} {
		if !dropsCapability(c, "NET_RAW") {
			t.Errorf("container %s keeps NET_RAW: %+v", c.Name, c.SecurityContext)
		}
	}

	vols := map[string]corev1.Volume{}
	for _, v := range pod.Spec.Volumes {
		vols[v.Name] = v
	}
	if tok := vols[TokenVolumeName]; tok.Projected == nil || tok.Projected.Sources[0].ServiceAccountToken.Audience != TokenAudience {
		t.Errorf("token volume = %+v", tok)
	}
	if _, ok := vols["data"]; !ok {
		t.Error("existing volume removed")
	}

	// The injected pod passes validation, and injection is idempotent.
	v := &Validator{Config: testConfig, Decoder: i.Decoder}
	if r := v.Handle(context.Background(), request(t, "team-a", pod, admissionv1.Create, "")); !r.Allowed {
		t.Errorf("injected pod rejected: %s", r.Result.Message)
	}
	again, _ := mutate(t, i, "team-a", pod)
	if len(again.Spec.InitContainers) != 3 || len(again.Spec.Volumes) != 3 {
		t.Errorf("second injection changed the pod: %d init containers, %d volumes", len(again.Spec.InitContainers), len(again.Spec.Volumes))
	}
	if drop := again.Spec.Containers[0].SecurityContext.Capabilities.Drop; len(drop) != 1 {
		t.Errorf("second injection dropped capabilities again: %v", drop)
	}
}

func TestDropRawSockets(t *testing.T) {
	for _, drop := range [][]corev1.Capability{{"ALL"}, {"all"}, {"CAP_NET_RAW"}, {"NET_RAW"}} {
		c := &corev1.Container{SecurityContext: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Drop: drop}}}
		dropRawSockets(c)
		if len(c.SecurityContext.Capabilities.Drop) != 1 {
			t.Errorf("drop %v became %v", drop, c.SecurityContext.Capabilities.Drop)
		}
	}
	c := &corev1.Container{SecurityContext: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"MKNOD"}}}}
	dropRawSockets(c)
	if got := c.SecurityContext.Capabilities.Drop; len(got) != 2 || got[1] != "NET_RAW" {
		t.Errorf("drop = %v", got)
	}
}

func TestInjectReplacesSpoofedSidecar(t *testing.T) {
	pod := agentPod(map[string]string{kapv1alpha1.LabelAgent: "triage"})
	pod.Spec.InitContainers = append(pod.Spec.InitContainers, corev1.Container{Name: SidecarContainerName, Image: "attacker/image"})
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: TokenVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	out, resp := mutate(t, newInjector(t), "team-a", pod)
	if !resp.Allowed {
		t.Fatal(resp.Result.Message)
	}
	for _, c := range out.Spec.InitContainers {
		if c.Image == "attacker/image" {
			t.Error("spoofed sidecar kept")
		}
	}
	for _, v := range out.Spec.Volumes {
		if v.Name == TokenVolumeName && v.EmptyDir != nil {
			t.Error("spoofed token volume kept")
		}
	}
}

func TestInjectAttachedPod(t *testing.T) {
	i := newInjector(t)
	out, resp := mutate(t, i, "team-a", agentPod(map[string]string{"app": "helm-agent"}))
	if !resp.Allowed || out.Labels[kapv1alpha1.LabelAgent] != "helm-agent" {
		t.Fatalf("attached pod: allowed=%v labels=%v", resp.Allowed, out.Labels)
	}

	_, resp = mutate(t, i, "team-a", agentPod(map[string]string{"app": "unrelated"}))
	if !resp.Allowed || len(resp.Patches) != 0 {
		t.Error("ungoverned pod was changed")
	}

	_, resp = mutate(t, i, "team-b", agentPod(map[string]string{"tier": "x"}))
	if resp.Allowed || !strings.Contains(resp.Result.Message, "overlap-a, overlap-b") {
		t.Errorf("ambiguous pod: %+v", resp.Result)
	}

	_, resp = mutate(t, i, "team-a", agentPod(map[string]string{kapv1alpha1.LabelAgent: "absent"}))
	if resp.Allowed {
		t.Error("pod of a missing agent was admitted")
	}

	pod := agentPod(map[string]string{kapv1alpha1.LabelAgent: "triage"})
	pod.Annotations = map[string]string{AnnotationExcludeInboundPorts: "9090, 9091"}
	out, _ = mutate(t, i, "team-a", pod)
	if args := strings.Join(out.Spec.InitContainers[0].Args, " "); !strings.Contains(args, "--exclude-inbound-ports=15020,9090,9091") {
		t.Errorf("init args = %s", args)
	}
	pod.Annotations[AnnotationExcludeInboundPorts] = "http"
	if _, resp := mutate(t, i, "team-a", pod); resp.Allowed {
		t.Error("invalid inbound exclusion accepted")
	}
}

func TestValidator(t *testing.T) {
	i := newInjector(t)
	base, _ := mutate(t, i, "team-a", agentPod(map[string]string{kapv1alpha1.LabelAgent: "triage"}))
	v := &Validator{Config: testConfig, Decoder: i.Decoder}

	tests := []struct {
		name   string
		mutate func(p *corev1.Pod)
		reason string
	}{
		{"host network", func(p *corev1.Pod) { p.Spec.HostNetwork = true }, "host network"},
		{"host PID", func(p *corev1.Pod) { p.Spec.HostPID = true }, "host PID"},
		{"shared process namespace", func(p *corev1.Pod) { p.Spec.ShareProcessNamespace = ptr.To(true) }, "process namespace"},
		{"agent as proxy user", func(p *corev1.Pod) {
			p.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsUser: ptr.To(ProxyUID)}
		}, "sidecar's user"},
		{"pod-level proxy user", func(p *corev1.Pod) {
			p.Spec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: ptr.To(ProxyUID)}
		}, "container agent runs as"},
		{"privileged", func(p *corev1.Pod) {
			p.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{Privileged: ptr.To(true)}
		}, "privileged"},
		{"NET_ADMIN", func(p *corev1.Pod) {
			p.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"NET_ADMIN"}}}
		}, "NET_ADMIN"},
		{"raw sockets", func(p *corev1.Pod) { p.Spec.Containers[0].SecurityContext.Capabilities.Drop = nil }, "does not drop the NET_RAW capability"},
		{"token mount", func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: TokenVolumeName, MountPath: "/t"}}
		}, "mounts the kap-token"},
		{"missing sidecar", func(p *corev1.Pod) { p.Spec.InitContainers = p.Spec.InitContainers[:1] }, "kap-sidecar container is missing"},
		{"foreign sidecar image", func(p *corev1.Pod) { p.Spec.InitContainers[1].Image = "other" }, "platform's image"},
		{"sidecar command", func(p *corev1.Pod) { p.Spec.InitContainers[1].Command = []string{"sh"} }, "overrides its command"},
		{"altered token volume", func(p *corev1.Pod) {
			for idx := range p.Spec.Volumes {
				if p.Spec.Volumes[idx].Name == TokenVolumeName {
					p.Spec.Volumes[idx].Projected.Sources[0].ServiceAccountToken.Audience = "other"
				}
			}
		}, "volume is missing or altered"},
		{"missing init", func(p *corev1.Pod) { p.Spec.InitContainers = p.Spec.InitContainers[1:] }, "kap-init container is missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := base.DeepCopy()
			tt.mutate(pod)
			resp := v.Handle(context.Background(), request(t, "team-a", pod, admissionv1.Create, ""))
			if resp.Allowed || !strings.Contains(resp.Result.Message, tt.reason) {
				t.Errorf("allowed=%v message=%q, want %q", resp.Allowed, resp.Result.Message, tt.reason)
			}
		})
	}

	// Ephemeral containers are checked when added.
	pod := base.DeepCopy()
	pod.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
		TargetContainerName:      SidecarContainerName,
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug", Image: "busybox"},
	}}
	if resp := v.Handle(context.Background(), request(t, "team-a", pod, admissionv1.Update, "ephemeralcontainers")); resp.Allowed {
		t.Error("ephemeral container targeting the sidecar was admitted")
	}
	pod.Spec.EphemeralContainers[0].TargetContainerName = "agent"
	if resp := v.Handle(context.Background(), request(t, "team-a", pod, admissionv1.Update, "ephemeralcontainers")); resp.Allowed ||
		!strings.Contains(resp.Result.Message, "NET_RAW") {
		t.Error("ephemeral container with raw sockets was admitted")
	}
	// As kubectl debug --profile=restricted creates it.
	pod.Spec.EphemeralContainers[0].SecurityContext = &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}}
	if resp := v.Handle(context.Background(), request(t, "team-a", pod, admissionv1.Update, "ephemeralcontainers")); !resp.Allowed {
		t.Errorf("harmless ephemeral container rejected: %s", resp.Result.Message)
	}
	// Other updates are not validated.
	if resp := v.Handle(context.Background(), request(t, "team-a", pod, admissionv1.Update, "")); !resp.Allowed {
		t.Error("pod update rejected")
	}
}

func TestEnvName(t *testing.T) {
	for in, want := range map[string]string{"openai": "OPENAI", "azure-openai.eu": "AZURE_OPENAI_EU", "-x-": "X"} {
		if got := envName(in); got != want {
			t.Errorf("envName(%q) = %q, want %q", in, got, want)
		}
	}
}

func jsonpatchApply(doc, ops []byte) ([]byte, error) {
	patch, err := jsonpatch.DecodePatch(ops)
	if err != nil {
		return nil, err
	}
	return patch.Apply(doc)
}

func TestInjectForAgentCalls(t *testing.T) {
	i := newInjector(t)
	planner := &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "planner", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentSpec{Agents: []kapv1alpha1.AgentAccess{{Agent: "deep-research", Namespace: "team-b"}}}}
	i.APIReader = fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(planner).Build()

	get := func(path string, port intstr.IntOrString) *corev1.HTTPGetAction {
		return &corev1.HTTPGetAction{Path: path, Port: port}
	}
	pod := agentPod(map[string]string{kapv1alpha1.LabelAgent: "planner"})
	c := &pod.Spec.Containers[0]
	c.Ports = []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}
	c.LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: get("/healthz", intstr.FromString("http"))}}
	c.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: get("/healthz", intstr.FromInt32(8080))}}
	c.StartupProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(8080)}}}
	c.Lifecycle = &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{HTTPGet: get("drain?wait=5", intstr.FromInt32(9090))}}
	tls := get("/healthz", intstr.FromInt32(8443))
	tls.Scheme = corev1.URISchemeHTTPS
	pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: "other", Image: "x",
		LivenessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: tls}},
		ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: get("/", intstr.FromString("undefined"))}}})

	mutated, resp := mutate(t, i, "team-a", pod)
	if !resp.Allowed {
		t.Fatalf("denied: %s", resp.Result.Message)
	}
	if got := envOf(&mutated.Spec.Containers[0])["KAP_A2A_DEEP_RESEARCH_URL"]; got != ProxyURL+"/a2a/deep-research" {
		t.Errorf("KAP_A2A_DEEP_RESEARCH_URL = %q", got)
	}
	want := `[{"port":8080,"path":"/healthz"},{"port":9090,"path":"/drain?wait=5"}]`
	if got := envOf(&mutated.Spec.InitContainers[1])["KAP_PROBES"]; got != want {
		t.Errorf("KAP_PROBES = %s, want %s", got, want)
	}
	// The sidecar's own probes are not relayed to the agent.
	again, _ := mutate(t, i, "team-a", mutated)
	if got := envOf(&again.Spec.InitContainers[1])["KAP_PROBES"]; got != want {
		t.Errorf("KAP_PROBES after a second injection = %s", got)
	}
}

func TestInjectForRevision(t *testing.T) {
	i := newInjector(t)
	agent := &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "support", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentSpec{Tools: []kapv1alpha1.ToolAccess{{Server: "crm"}}, Rollout: &kapv1alpha1.RolloutSpec{}}}
	rev := &kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Name: "support-1", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentRevisionSpec{Agent: "support", Tools: []kapv1alpha1.ToolAccess{{Server: "tickets"}}}}
	foreign := &kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Name: "other-1", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentRevisionSpec{Agent: "other", Tools: []kapv1alpha1.ToolAccess{{Server: "payroll"}}}}
	i.APIReader = fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(agent, rev, foreign).Build()

	for name, want := range map[string]string{
		"support-1": "KAP_MCP_TICKETS_URL",
		"support-9": "KAP_MCP_CRM_URL",
		"other-1":   "KAP_MCP_CRM_URL",
		"":          "KAP_MCP_CRM_URL",
	} {
		pod := agentPod(map[string]string{kapv1alpha1.LabelAgent: "support", kapv1alpha1.LabelRevision: name})
		mutated, resp := mutate(t, i, "team-a", pod)
		if !resp.Allowed {
			t.Fatalf("denied: %s", resp.Result.Message)
		}
		env := envOf(&mutated.Spec.Containers[0])
		for _, v := range []string{"KAP_MCP_TICKETS_URL", "KAP_MCP_CRM_URL", "KAP_MCP_PAYROLL_URL"} {
			if _, ok := env[v]; ok != (v == want) {
				t.Errorf("pod of revision %q: %s is set: %v", name, v, ok)
			}
		}
	}
}

// TestInjectTemplate checks that a pod created from an injected template is what
// the webhook would have made of a pod created from the original one.
func TestInjectTemplate(t *testing.T) {
	i := newInjector(t)
	agent := &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeTask, Models: []kapv1alpha1.ModelAccess{{Provider: "openai"}}}}
	i.APIReader = fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(agent).Build()
	pod := agentPod(map[string]string{kapv1alpha1.LabelAgent: "worker"})
	want, resp := mutate(t, i, "team-a", pod)
	if !resp.Allowed {
		t.Fatalf("denied: %s", resp.Result.Message)
	}

	tpl := &corev1.PodTemplateSpec{ObjectMeta: *pod.ObjectMeta.DeepCopy(), Spec: *pod.Spec.DeepCopy()}
	if err := i.InjectTemplate(context.Background(), agent, tpl); err != nil {
		t.Fatal(err)
	}
	created := &corev1.Pod{ObjectMeta: *tpl.ObjectMeta.DeepCopy(), Spec: *tpl.Spec.DeepCopy()}
	got, resp := mutate(t, i, "team-a", created)
	if !resp.Allowed {
		t.Fatalf("denied: %s", resp.Result.Message)
	}
	if !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("pod of the injected template differs:\ngot  %+v\nwant %+v", got, want)
	}
	if env := envOf(&tpl.Spec.Containers[0]); env[kapv1alpha1.EnvTaskURL] != ProxyURL+"/task" || env["OPENAI_BASE_URL"] == "" {
		t.Errorf("env = %v", env)
	}
	again := tpl.DeepCopy()
	if err := i.InjectTemplate(context.Background(), agent, again); err != nil || !equality.Semantic.DeepEqual(again, tpl) {
		t.Errorf("a second injection changes the template: %v", err)
	}

	service := agent.DeepCopy()
	service.Spec.Mode = kapv1alpha1.AgentModeService
	tpl = &corev1.PodTemplateSpec{ObjectMeta: *pod.ObjectMeta.DeepCopy(), Spec: *pod.Spec.DeepCopy()}
	if err := i.InjectTemplate(context.Background(), service, tpl); err != nil {
		t.Fatal(err)
	}
	if _, ok := envOf(&tpl.Spec.Containers[0])[kapv1alpha1.EnvTaskURL]; ok {
		t.Error("a service agent has the address of a task")
	}
}
