//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
)

// whoamiScript calls the whoami tool of the mock MCP server, which returns
// the identity headers it received.
const whoamiScript = `
set -u
call() {
  curl -sS -f -X POST "$KAP_MCP_MOCK_TOOLS_URL" -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' -d "$1"
  echo
}
call '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"e2e","version":"1"}}}' || exit 10
call '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","arguments":{}}}' || exit 11
echo "DONE"
`

// TestAgentIdentityTokens checks that a tool server configured for identity
// tokens receives a token that identifies the calling agent, pod and run, and
// that verifies against the key set the server publishes.
func TestAgentIdentityTokens(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	deployMockLLM(t, ns)
	toolsURL := fmt.Sprintf("http://mockllm.%s.svc:8080/mcp", ns)

	objs := []client.Object{
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "mock-tools", Namespace: ns},
			Spec: kapv1alpha1.ToolServerSpec{
				URL:           toolsURL,
				IdentityToken: &kapv1alpha1.IdentityTokenSpec{},
			},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "caller", Namespace: ns},
			Spec: kapv1alpha1.AgentSpec{
				Mode:  kapv1alpha1.AgentModeTask,
				Tools: []kapv1alpha1.ToolAccess{{Server: "mock-tools"}},
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", whoamiScript)}},
				}},
			},
		},
		&kapv1alpha1.AgentTask{
			ObjectMeta: metav1.ObjectMeta{Name: "whoami", Namespace: ns},
			Spec:       kapv1alpha1.AgentTaskSpec{Agent: "caller"},
		},
	}
	for _, obj := range objs {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	pod := waitForTask(t, ns, "whoami")
	logs, err := podLogs(ctx, ns, pod.Name, "agent")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`\\"authorization\\":\\"([A-Za-z0-9_.-]+)\\"`).FindStringSubmatch(logs)
	if match == nil {
		t.Fatalf("the tool server received no identity token:\n%s", logs)
	}
	token := match[1]

	// Tool servers verify tokens with the key set the server publishes.
	discovery := serverWellKnown(t, identityDiscoveryPath)
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.Unmarshal(discovery, &doc); err != nil || doc.Issuer != "https://kap-server.kap-system.svc" ||
		doc.JWKSURI != doc.Issuer+identityJWKSPath {
		t.Fatalf("discovery document = %s", discovery)
	}
	var keys identity.JWKS
	if err := json.Unmarshal(serverWellKnown(t, identityJWKSPath), &keys); err != nil {
		t.Fatal(err)
	}
	claims, err := identity.Verify(token, keys, toolsURL, time.Now())
	if err != nil {
		t.Fatalf("verifying the token: %v", err)
	}
	want := identity.AgentClaims{
		Namespace: ns, Agent: "caller", ServiceAccount: pod.Spec.ServiceAccountName,
		Pod: identity.Pod{Name: pod.Name, UID: string(pod.UID)}, Run: string(pod.UID),
	}
	if claims.Kap != want || claims.Subject != identity.Subject(ns, "caller") || claims.Issuer != doc.Issuer {
		t.Errorf("claims = %+v, want %+v", claims, want)
	}
}

const (
	identityDiscoveryPath = "/.well-known/openid-configuration"
	identityJWKSPath      = "/.well-known/jwks.json"
)

// serverWellKnown reads a path of the server through the API server's service
// proxy.
func serverWellKnown(t *testing.T, path string) []byte {
	t.Helper()
	var body []byte
	eventually(t, "the server's "+path, func(ctx context.Context) error {
		var err error
		body, err = clientset.CoreV1().Services("kap-system").ProxyGet("https", "kap-server", "443", path, nil).DoRaw(ctx)
		return err
	})
	return body
}

// waitForTask waits for an AgentTask to succeed and returns its pod.
func waitForTask(t *testing.T, ns, name string) *corev1.Pod {
	t.Helper()
	var pod *corev1.Pod
	eventually(t, "task "+name+" to finish", func(ctx context.Context) error {
		task := &kapv1alpha1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, task); err != nil {
			return err
		}
		if !task.IsFinished() {
			return fmt.Errorf("phase = %q", task.Status.Phase)
		}
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1alpha1.LabelAgentTask: name}); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("task pod not found")
		}
		pod = &pods.Items[0]
		if task.Status.Phase != kapv1alpha1.AgentTaskSucceeded {
			logs, _ := podLogs(ctx, ns, pod.Name, "agent")
			sidecarLogs, _ := podLogs(ctx, ns, pod.Name, "kap-sidecar")
			t.Fatalf("task phase %q: %s\nagent logs:\n%s\nsidecar logs:\n%s", task.Status.Phase, task.Status.Message, logs, sidecarLogs)
		}
		return nil
	})
	return pod
}
