package access

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
	"github.com/MinhQuang02/kube-agent-platform/internal/webhook"
)

var now = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

func testRBAC() *RBAC {
	sa := func(ns, name string) rbacv1.Subject {
		return rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Namespace: ns, Name: name}
	}
	return NewRBAC(
		[]rbacv1.Role{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "db-reader"},
				Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{"db"}, Verbs: []string{"get"}}}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "shared", Name: "config-reader"},
				Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list"}}}},
		},
		[]rbacv1.ClusterRole{
			{ObjectMeta: metav1.ObjectMeta{Name: "secret-lister"},
				Rules: []rbacv1.PolicyRule{{APIGroups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"list", "delete"}}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "system:discovery"},
				Rules: []rbacv1.PolicyRule{{NonResourceURLs: []string{"/api"}, Verbs: []string{"get"}}}},
		},
		[]rbacv1.RoleBinding{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage-db"},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "kap-agent-triage"}},
				RoleRef:  rbacv1.RoleRef{Kind: "Role", Name: "db-reader"}},
			// A binding in another namespace grants permissions there.
			{ObjectMeta: metav1.ObjectMeta{Namespace: "shared", Name: "readers"},
				Subjects: []rbacv1.Subject{sa("team-a", "kap-agent-triage")},
				RoleRef:  rbacv1.RoleRef{Kind: "Role", Name: "config-reader"}},
			// Bindings of other service accounts do not apply.
			{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "other"},
				Subjects: []rbacv1.Subject{sa("team-a", "other")},
				RoleRef:  rbacv1.RoleRef{Kind: "Role", Name: "db-reader"}},
		},
		[]rbacv1.ClusterRoleBinding{
			{ObjectMeta: metav1.ObjectMeta{Name: "team-a-listers"},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.GroupKind, Name: "system:serviceaccounts:team-a"}},
				RoleRef:  rbacv1.RoleRef{Kind: "ClusterRole", Name: "secret-lister"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "system:discovery", Labels: map[string]string{bootstrapLabel: "rbac-defaults"}},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.GroupKind, Name: "system:authenticated"}},
				RoleRef:  rbacv1.RoleRef{Kind: "ClusterRole", Name: "system:discovery"}},
		},
	)
}

func testInputs() *Inputs {
	since := now.Add(-14 * 24 * time.Hour)
	last := now.Add(-time.Hour)
	podSpec := corev1.PodSpec{
		ServiceAccountName: "kap-agent-triage",
		Volumes: []corev1.Volume{
			{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "triage-tls"}}},
		},
		Containers: []corev1.Container{
			{Name: "agent", Env: []corev1.EnvVar{{Name: "DB_PASSWORD", ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "db"}, Key: "password"},
			}}}},
			{Name: webhook.SidecarContainerName, EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "platform-only"},
			}}}},
		},
	}
	return &Inputs{
		Agent: &kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage", CreationTimestamp: metav1.NewTime(now.Add(-30 * 24 * time.Hour))},
			Spec: kapv1alpha1.AgentSpec{
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{Spec: podSpec}},
				Models: []kapv1alpha1.ModelAccess{
					{Provider: "openai", Allow: []string{"gpt-5*", "o3"}},
					{Provider: "anthropic"},
				},
				Tools:  []kapv1alpha1.ToolAccess{{Server: "tickets", Allow: []string{"search", "close"}}},
				Agents: []kapv1alpha1.AgentAccess{{Agent: "researcher", Namespace: "team-b"}, {Agent: "writer"}},
				Egress: &kapv1alpha1.EgressSpec{AllowedHosts: []string{"*.example.com", "api.github.com"}},
			},
			Status: kapv1alpha1.AgentStatus{ServiceAccountName: "kap-agent-triage"},
		},
		Providers: map[string]*kapv1alpha1.ModelProvider{
			"openai": {Spec: kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeOpenAI,
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "openai-key", Key: "apiKey"}}},
			"anthropic": {Spec: kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeAnthropic, BaseURL: "https://llm.internal/anthropic"}},
		},
		ToolServers: map[string]*kapv1alpha1.ToolServer{
			"tickets": {Spec: kapv1alpha1.ToolServerSpec{URL: "http://tickets.team-a.svc/mcp",
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "tickets-token", Key: "token"}}},
		},
		Agents: map[client.ObjectKey]*kapv1alpha1.Agent{
			{Namespace: "team-b", Name: "researcher"}: {ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "researcher"},
				Spec: kapv1alpha1.AgentSpec{A2A: &kapv1alpha1.A2ASpec{URL: "http://researcher", Callers: []kapv1alpha1.A2ACaller{{Namespace: "team-a"}}}}},
			{Namespace: "team-a", Name: "writer"}: {ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "writer"}},
		},
		Pods: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "triage-abc"}, Spec: podSpec}},
		RBAC: testRBAC(),
		Observed: []store.Access{
			{Kind: store.AccessModel, Target: "openai/gpt-5-mini", Allowed: 40, LastAllowed: &last},
			{Kind: store.AccessModel, Target: "openai/gpt-4o", Denied: 3, LastDenied: &last},
			{Kind: store.AccessTool, Target: "tickets/search", Allowed: 12, Denied: 2, LastAllowed: &last, LastDenied: &last},
			{Kind: store.AccessAgent, Target: "team-b/researcher", Allowed: 7, LastAllowed: &last},
			{Kind: store.AccessHost, Target: "docs.example.com", Allowed: 5, LastAllowed: &last},
		},
		ObservedSince: &since,
	}
}

func grantNames(grants []recordsv1alpha1.Grant) string {
	var out []string
	for _, g := range grants {
		out = append(out, g.Grant)
	}
	return strings.Join(out, ",")
}

func TestComputeGrants(t *testing.T) {
	a := Compute(testInputs())
	if a.Kind != "AgentAccess" || a.Name != "triage" || a.Namespace != "team-a" {
		t.Errorf("object = %s %s/%s", a.Kind, a.Namespace, a.Name)
	}
	if got := grantNames(a.Models); got != "openai/gpt-5*,openai/o3,anthropic/*" {
		t.Errorf("models = %s", got)
	}
	if a.Models[0].Endpoint != kapv1alpha1.DefaultOpenAIBaseURL || a.Models[2].Endpoint != "https://llm.internal/anthropic" {
		t.Errorf("model endpoints = %s, %s", a.Models[0].Endpoint, a.Models[2].Endpoint)
	}
	if a.Models[0].Allowed != 40 || a.Models[0].LastAllowed == nil || a.Models[1].Allowed != 0 {
		t.Errorf("model use = %+v", a.Models)
	}
	if got := grantNames(a.Tools); got != "tickets/search,tickets/close" || a.Tools[0].Endpoint != "http://tickets.team-a.svc/mcp" {
		t.Errorf("tools = %s (%s)", got, a.Tools[0].Endpoint)
	}
	if got := grantNames(a.Agents); got != "team-b/researcher,team-a/writer" || a.Agents[0].Allowed != 7 ||
		a.Agents[0].Endpoint != "http://researcher" || a.Agents[1].Endpoint != "" {
		t.Errorf("agents = %+v", a.Agents)
	}
	if a.Hosts[0].Allowed != 5 || a.Hosts[1].Allowed != 0 {
		t.Errorf("hosts = %+v", a.Hosts)
	}
	if len(a.Credentials) != 2 || a.Credentials[0] != (recordsv1alpha1.Credential{Secret: "openai-key", Key: "apiKey", Via: "ModelProvider/openai"}) ||
		a.Credentials[1].Via != "ToolServer/tickets" {
		t.Errorf("credentials = %+v", a.Credentials)
	}
}

func TestComputePodAccess(t *testing.T) {
	a := Compute(testInputs())
	if len(a.ServiceAccounts) != 1 || a.ServiceAccounts[0] != "kap-agent-triage" {
		t.Errorf("service accounts = %v", a.ServiceAccounts)
	}
	var secrets []string
	for _, s := range a.Secrets {
		secrets = append(secrets, s.Namespace+"/"+s.Name+" "+strings.Join(s.Verbs, "|")+" via "+s.Via)
	}
	want := []string{
		"team-a/triage-tls mount via volume tls of the pod template",
		"team-a/db mount via env DB_PASSWORD of container agent of the pod template",
		"team-a/db get via RoleBinding/team-a/triage-db → Role/db-reader",
		"*/* list via ClusterRoleBinding/team-a-listers → ClusterRole/secret-lister",
	}
	if strings.Join(secrets, "\n") != strings.Join(want, "\n") {
		t.Errorf("secrets =\n%s\nwant\n%s", strings.Join(secrets, "\n"), strings.Join(want, "\n"))
	}
	var perms []string
	for _, p := range a.Permissions {
		perms = append(perms, p.Namespace+" "+strings.Join(p.Resources, ",")+" "+p.Via)
	}
	if len(perms) != 3 || !strings.HasPrefix(perms[1], "shared configmaps RoleBinding/shared/readers") || !strings.HasPrefix(perms[2], " * ") {
		t.Errorf("permissions = %q", perms)
	}
}

func TestComputeFindings(t *testing.T) {
	a := Compute(testInputs())
	var got []string
	for _, f := range a.Findings {
		got = append(got, f.Type+" "+f.Kind+" "+f.Target+": "+f.Message)
	}
	want := []string{
		"BroadGrant Model anthropic/*: all models of ModelProvider anthropic are granted",
		"BroadGrant Secret */*: all secrets of all namespaces can be read through ClusterRoleBinding/team-a-listers → ClusterRole/secret-lister",
		"DeniedAccess Model openai/gpt-4o: 3 requests denied without a grant",
		"DeniedAccess Tool tickets/search: 2 requests denied by policies although granted by tickets/search",
		"UnusedGrant Model openai/o3: not used since 2026-12-05",
		"UnusedGrant Model anthropic/*: not used since 2026-12-05",
		"UnusedGrant Tool tickets/close: not used since 2026-12-05",
		"UnusedGrant Agent team-a/writer: not used since 2026-12-05",
		"UnusedGrant Host api.github.com: not used since 2026-12-05",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(a.Observed) != 5 || a.Observed[1].Grant != "" || a.Observed[2].Grant != "tickets/search" ||
		a.Observed[3].Grant != "team-b/researcher" || a.Observed[4].Grant != "*.example.com" {
		t.Errorf("observed = %+v", a.Observed)
	}

	// An agent younger than the observation period has no unused grants yet,
	// and without recording there is nothing observed.
	in := testInputs()
	in.Agent.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
	for _, f := range Compute(in).Findings {
		if f.Type == recordsv1alpha1.FindingUnusedGrant {
			t.Errorf("unexpected finding for a new agent: %+v", f)
		}
	}
	in = testInputs()
	in.Observed, in.ObservedSince = nil, nil
	a = Compute(in)
	if a.ObservedSince != nil || len(a.Observed) != 0 || len(a.Findings) != 2 {
		t.Errorf("without recording: observed %v, findings %+v", a.Observed, a.Findings)
	}
}

func TestComputeAttachedAgent(t *testing.T) {
	in := testInputs()
	in.Agent.Spec.Workload = kapv1alpha1.AgentWorkload{Selector: &metav1.LabelSelector{}}
	in.Agent.Status.ServiceAccountName = ""
	in.Pods = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "helm-pod"}}}
	a := Compute(in)
	if len(a.ServiceAccounts) != 1 || a.ServiceAccounts[0] != "default" {
		t.Errorf("service accounts = %v", a.ServiceAccounts)
	}
	// Only the group binding of all service accounts of the namespace applies.
	if len(a.Secrets) != 1 || a.Secrets[0].Namespace != "*" {
		t.Errorf("secrets = %+v", a.Secrets)
	}
}

func TestSelector(t *testing.T) {
	a := Compute(testInputs())
	for selector, want := range map[string]bool{
		"reaches.model=openai/gpt-5.1":           true,
		"reaches.model=openai/gpt-4o":            false,
		"reaches.model=anthropic/claude":         true,
		"reaches.tool=tickets/close":             true,
		"reaches.tool=tickets/delete":            false,
		"reaches.host=docs.example.com":          true,
		"reaches.host=example.com":               false,
		"reaches.modelProvider=anthropic":        true,
		"reaches.toolServer=wiki":                false,
		"reaches.secret=openai-key":              true,
		"reaches.secret=triage-tls":              true,
		"reaches.secret=other-ns/anything":       true,
		"reaches.agent=team-b/researcher":        true,
		"reaches.agent=team-c/researcher":        false,
		"uses.agent=team-b/researcher":           true,
		"uses.agent=team-a/writer":               false,
		"uses.model=openai/gpt-5-mini":           true,
		"uses.model=openai/gpt-4o":               false,
		"uses.host=docs.example.com":             true,
		"uses.tool!=tickets/search":              false,
		"metadata.name=triage,reaches.host=x.io": false,
		"metadata.namespace=team-a":              true,
	} {
		s, err := ParseSelector(selector)
		if err != nil {
			t.Fatalf("ParseSelector(%q): %v", selector, err)
		}
		if got := s.Matches(&a); got != want {
			t.Errorf("%s: Matches = %v, want %v", selector, got, want)
		}
	}
	if _, err := ParseSelector("spec.mode=Task"); err == nil {
		t.Error("unknown field accepted")
	}
}
