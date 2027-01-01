package config

import (
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

func bundle() *Bundle {
	return &Bundle{
		Version: "v1",
		Agent: kapv1beta1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", Labels: map[string]string{"tier": "prod"}},
			Spec: kapv1beta1.AgentSpec{
				Mode:   kapv1beta1.AgentModeTask,
				Models: []kapv1beta1.ModelAccess{{Provider: "openai"}},
				Tools:  []kapv1beta1.ToolAccess{{Server: "tickets"}},
				Limits: &kapv1beta1.RunLimits{MaxSteps: ptr.To[int32](20), MaxCost: ptr.To(kapv1beta1.Money("1.00"))},
			},
		},
		Providers: []kapv1beta1.ModelProvider{{
			ObjectMeta: metav1.ObjectMeta{Name: "openai"},
			Spec: kapv1beta1.ModelProviderSpec{
				Type:           kapv1beta1.ProviderTypeOpenAI,
				CredentialsRef: &kapv1beta1.SecretKeyReference{Name: "openai", Key: "api-key"},
				Models: []kapv1beta1.ModelDefinition{{
					Name:    "gpt-5-mini",
					Pricing: &kapv1beta1.ModelPricing{InputPerMillionTokens: "0.25", OutputPerMillionTokens: "2.00"},
				}},
			},
		}},
		ToolServers: []kapv1beta1.ToolServer{{
			ObjectMeta: metav1.ObjectMeta{Name: "tickets"},
			Spec:       kapv1beta1.ToolServerSpec{URL: "http://tickets.tools.svc:8080/mcp/"},
		}, {
			ObjectMeta: metav1.ObjectMeta{Name: "billing"},
			Spec: kapv1beta1.ToolServerSpec{URL: "http://billing.tools.svc:8080/mcp",
				IdentityToken: &kapv1beta1.IdentityTokenSpec{}},
		}},
		Credentials: map[string]string{"openai/api-key": "sk-test"},
	}
}

func TestBuild(t *testing.T) {
	c, _ := policy.NewCompiler()
	b := bundle()
	b.Policies = []kapv1beta1.AgentPolicy{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "prod", Namespace: "team-a"},
			Spec: kapv1beta1.AgentPolicySpec{
				AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "prod"}},
				Rules:         []kapv1beta1.PolicyRule{{Name: "r", Action: kapv1beta1.RuleActionDeny, Match: kapv1beta1.RuleMatch{Tools: []string{"*/delete_*"}}}},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "dev", Namespace: "team-a"},
			Spec: kapv1beta1.AgentPolicySpec{
				AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "dev"}},
				Rules:         []kapv1beta1.PolicyRule{{Name: "r", Action: kapv1beta1.RuleActionDeny}},
			},
		},
	}
	s, err := Build(c, b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Agent.Name != "triage" || s.Agent.Mode != kapv1beta1.AgentModeTask || s.Version != "v1" {
		t.Errorf("agent = %+v", s.Agent)
	}
	if len(s.Policies) != 1 || s.Policies[0].Key != "team-a/prod" {
		t.Errorf("policies = %+v", s.Policies)
	}
	if s.Limits.MaxSteps != 20 || s.Limits.MaxCost != money.MustParse("1.00") {
		t.Errorf("limits = %+v", s.Limits)
	}
	p := s.Providers["openai"]
	if p == nil || p.Credential != "sk-test" || p.BaseURL.String() != kapv1beta1.DefaultOpenAIBaseURL {
		t.Fatalf("provider = %+v", p)
	}
	if p.Pricing("gpt-5-mini").Output != money.MustParse("2.00") || p.Pricing("unknown").Input != 0 {
		t.Error("pricing not built")
	}
	if ts := s.ToolServers["tickets"]; ts == nil || ts.URL.Path != "/mcp" || ts.Credential != "" || ts.IdentityHeader != "" {
		t.Errorf("tool server = %+v", ts)
	}
	if ts := s.ToolServers["billing"]; ts == nil || ts.IdentityHeader != "Authorization" {
		t.Errorf("tool server with identity tokens = %+v", ts)
	}
	if s.PayloadCapture != kapv1beta1.PayloadCaptureMetadata {
		t.Errorf("payload capture = %q", s.PayloadCapture)
	}
}

func TestBuildInvalidPolicyFailsClosed(t *testing.T) {
	c, _ := policy.NewCompiler()
	b := bundle()
	b.Policies = []kapv1beta1.AgentPolicy{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "broken", Namespace: "team-a"},
			Spec: kapv1beta1.AgentPolicySpec{Rules: []kapv1beta1.PolicyRule{
				{Name: "r", Action: kapv1beta1.RuleActionDeny, When: "run.steps >"},
			}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "broken-dry", Namespace: "team-a"},
			Spec: kapv1beta1.AgentPolicySpec{Mode: kapv1beta1.PolicyModeDryRun, Rules: []kapv1beta1.PolicyRule{
				{Name: "r", Action: kapv1beta1.RuleActionDeny, When: "run.steps >"},
			}},
		},
	}
	s, err := Build(c, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Policies) != 1 {
		t.Fatalf("got %d policies, want the fail-closed replacement only", len(s.Policies))
	}
	d := policy.Authorize(s.Capabilities, s.Policies, policy.Input{
		Agent:   s.Agent,
		Request: policy.Request{Operation: kapv1beta1.OperationModelCall, Provider: "openai", Model: "gpt-5-mini"},
	})
	if d.Allowed || !strings.Contains(d.Reason, "team-a/broken is invalid") {
		t.Errorf("decision = %+v", d)
	}
}

func TestBuildErrors(t *testing.T) {
	c, _ := policy.NewCompiler()
	b := bundle()
	b.ToolServers[0].Spec.URL = "ftp://nope"
	b.Providers[0].Spec.Models[0].Pricing.InputPerMillionTokens = "abc"
	_, err := Build(c, b)
	if err == nil || !strings.Contains(err.Error(), "tool server tickets") || !strings.Contains(err.Error(), "model gpt-5-mini") {
		t.Errorf("Build() error = %v", err)
	}
	b = bundle()
	b.Agent.Spec.Limits.MaxCost = ptr.To(kapv1beta1.Money("x"))
	if _, err := Build(c, b); err == nil {
		t.Error("invalid limits accepted")
	}
}

func TestBuildUsers(t *testing.T) {
	c, _ := policy.NewCompiler()
	b := bundle()
	b.Agent.Spec.Mode = kapv1beta1.AgentModeService
	b.Agent.Spec.Users = &kapv1beta1.UsersSpec{IdentityProvider: "corp", Audiences: []string{"triage"}, Required: true}
	b.ToolServers[0].Spec.UserToken = &kapv1beta1.UserTokenSpec{Audience: "tickets", Resource: "https://tickets", Scopes: []string{"read"}}
	b.Peers = []PeerRef{{Namespace: "team-a", Name: "crm", URL: "http://crm", Users: &PeerUsers{Issuer: "https://login", Audience: "crm", Header: "Authorization"}}}
	b.Agent.Spec.Agents = []kapv1beta1.AgentAccess{{Agent: "crm"}}

	// The provider does not exist, which must not make users optional.
	s, err := Build(c, b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Users == nil || s.Users.Provider != nil || !s.Users.Required || s.Users.Header != "Authorization" {
		t.Errorf("users without a provider = %+v", s.Users)
	}

	b.IdentityProvider = &kapv1beta1.IdentityProvider{Spec: kapv1beta1.IdentityProviderSpec{
		Issuer: "https://login", JWKSURL: "https://login/keys", Claims: &kapv1beta1.UserClaims{Username: "email", Groups: "groups"},
		TokenExchange: &kapv1beta1.TokenExchangeSpec{TokenURL: "https://login/token", ClientID: "kap",
			ClientSecretRef: kapv1beta1.SecretKeyReference{Name: "corp", Key: "secret"}, ClientAuthentication: kapv1beta1.ClientAuthenticationPost},
	}}
	b.Credentials["corp/secret"] = "s3cret"
	if s, err = Build(c, b); err != nil {
		t.Fatal(err)
	}
	p := s.Users.Provider
	if p == nil || p.Issuer != "https://login" || p.JWKSURL != "https://login/keys" || p.UsernameClaim != "email" || p.GroupsClaim != "groups" {
		t.Fatalf("provider = %+v", p)
	}
	if want := (oidc.ExchangeClient{TokenURL: "https://login/token", ID: "kap", Secret: "s3cret", SecretInBody: true}); p.Exchange == nil || *p.Exchange != want {
		t.Errorf("exchange client = %+v", p.Exchange)
	}
	u := s.ToolServers["tickets"].User
	if u == nil || u.Header != "Authorization" || u.Target.Audience != "tickets" || u.Target.Resource != "https://tickets" || !slices.Equal(u.Target.Scopes, []string{"read"}) {
		t.Errorf("token for the tool server = %+v", u)
	}
	if s.ToolServers["billing"].User != nil {
		t.Error("a tool server without userToken receives tokens of users")
	}
	for name, peer := range s.Peers {
		if peer.Users == nil || peer.Users.Audience != "crm" {
			t.Errorf("users of %s = %+v", name, peer.Users)
		}
	}
	if len(s.Peers) != 1 {
		t.Errorf("peers = %+v", s.Peers)
	}
}
