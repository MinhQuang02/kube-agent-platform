//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// loadResult is a line of the load generator's output.
type loadResult struct {
	Phase          string       `json:"phase"`
	Requests       int          `json:"requests"`
	Errors         int64        `json:"errors"`
	Concurrency    int          `json:"concurrency"`
	RequestsPerSec float64      `json:"requestsPerSecond"`
	Latency        percentiles  `json:"latencyMs"`
	TTFT           *percentiles `json:"ttftMs"`
}

type percentiles struct {
	P50, P90, P99, Max float64
}

// maxIdleSidecarMemory bounds the working set of an idle sidecar.
const maxIdleSidecarMemory = 64 << 20

// TestSidecarOverhead measures the latency that the sidecar adds to model
// calls, by sending the same requests to the mock model server from an
// ungoverned pod and from a governed task, one at a time, its throughput with
// concurrent requests, and the sidecar's memory. It runs only if
// KAP_E2E_PERF is set, and writes a Markdown report to KAP_E2E_PERF_REPORT
// if that is set.
func TestSidecarOverhead(t *testing.T) {
	if os.Getenv("KAP_E2E_PERF") == "" {
		t.Skip("set KAP_E2E_PERF to measure the overhead of the sidecar")
	}
	ns := namespace(t)
	ctx := context.Background()
	baseURL := deployMockLLM(t, ns, corev1.EnvVar{Name: "QUIET", Value: "1"})
	load := []string{"--requests=2000", "--warmup=200", "--concurrency=1", "--load-concurrency=8"}

	// The baseline calls the model server directly.
	baseline := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "baseline", Namespace: ns},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name:            "loadgen",
				Image:           mockLLMImage(),
				ImagePullPolicy: corev1.PullIfNotPresent,
				Command: append([]string{"/loadgen", "--url=" + baseURL + "/chat/completions",
					"--key=" + providerKey}, load...),
			}},
		},
	}
	if err := c.Create(ctx, baseline); err != nil {
		t.Fatal(err)
	}
	direct := loadResults(t, ns, baseline.Name, "loadgen")

	// The governed task sends the same load through its sidecar, after an idle
	// period in which the sidecar's memory is sampled.
	objs := []client.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "mock-llm", Namespace: ns},
			StringData: map[string]string{"api-key": providerKey},
		},
		&kapv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "mock", Namespace: ns},
			Spec: kapv1alpha1.ModelProviderSpec{
				Type:           kapv1alpha1.ProviderTypeOpenAI,
				BaseURL:        baseURL,
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "mock-llm", Key: "api-key"},
				Models: []kapv1alpha1.ModelDefinition{{
					Name:    "mock-1",
					Pricing: &kapv1alpha1.ModelPricing{InputPerMillionTokens: "1.00", OutputPerMillionTokens: "2.00"},
				}},
			},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "loadgen", Namespace: ns},
			Spec: kapv1alpha1.AgentSpec{
				Mode:   kapv1alpha1.AgentModeTask,
				Models: []kapv1alpha1.ModelAccess{{Provider: "mock"}},
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name:            "agent",
						Image:           mockLLMImage(),
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command: append([]string{"/loadgen", "--url=$(OPENAI_BASE_URL)/chat/completions",
							"--delay=30s"}, load...),
					}}},
				}},
			},
		},
		&kapv1alpha1.AgentTask{
			ObjectMeta: metav1.ObjectMeta{Name: "load", Namespace: ns},
			Spec:       kapv1alpha1.AgentTaskSpec{Agent: "loadgen"},
		},
	}
	for _, obj := range objs {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	var pod corev1.Pod
	eventually(t, "the task's pod to start", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1alpha1.LabelAgentTask: "load"}); err != nil {
			return err
		}
		if len(pods.Items) == 0 || pods.Items[0].Status.Phase == corev1.PodPending {
			return fmt.Errorf("task pod not running")
		}
		pod = pods.Items[0]
		return nil
	})
	memory := sampleSidecarMemory(ctx, t, &pod)
	governed := loadResults(t, ns, pod.Name, "agent")
	idle, peak := memory()

	report := overheadReport(direct, governed, idle, peak)
	t.Log("\n" + report)
	if path := os.Getenv("KAP_E2E_PERF_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
			t.Error(err)
		}
	}
	for _, results := range [][]loadResult{direct, governed} {
		for _, r := range results {
			if r.Errors > 0 {
				t.Errorf("%s phase: %d of %d requests failed", r.Phase, r.Errors, r.Requests)
			}
		}
	}
	if idle == 0 {
		t.Error("the sidecar's idle memory was not sampled")
	} else if idle > maxIdleSidecarMemory {
		t.Errorf("idle sidecar working set = %d MiB, want at most %d MiB", idle>>20, maxIdleSidecarMemory>>20)
	}
}

// loadResults waits for the load generator in a container to finish and
// returns its results.
func loadResults(t *testing.T, ns, pod, container string) []loadResult {
	t.Helper()
	var results []loadResult
	deadline := time.Now().Add(10 * time.Minute)
	for {
		logs, err := podLogs(context.Background(), ns, pod, container)
		if err == nil && strings.Contains(logs, "LOADGEN-DONE") {
			sc := bufio.NewScanner(strings.NewReader(logs))
			for sc.Scan() {
				var r loadResult
				if json.Unmarshal(sc.Bytes(), &r) == nil && r.Phase != "" {
					results = append(results, r)
				}
			}
			if len(results) != 3 {
				t.Fatalf("load generator output:\n%s", logs)
			}
			return results
		}
		if time.Now().After(deadline) {
			t.Fatalf("load generator in %s did not finish: %v\n%s", pod, err, logs)
		}
		time.Sleep(5 * time.Second)
	}
}

// sampleSidecarMemory samples the working set of the pod's sidecar from the
// kubelet's summary API until the returned function is called, which returns
// the working set of the idle sidecar, sampled before the load starts, and the
// peak working set.
func sampleSidecarMemory(ctx context.Context, t *testing.T, pod *corev1.Pod) func() (idle, peak uint64) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	var idle, peak uint64
	loadStarts := time.Now().Add(25 * time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if ws, err := sidecarWorkingSet(ctx, pod); err == nil && ws > 0 {
				mu.Lock()
				if time.Now().Before(loadStarts) {
					idle = ws
				}
				peak = max(peak, ws)
				mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
	return func() (uint64, uint64) {
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return idle, peak
	}
}

func sidecarWorkingSet(ctx context.Context, pod *corev1.Pod) (uint64, error) {
	raw, err := clientset.CoreV1().RESTClient().Get().
		AbsPath("/api/v1/nodes", pod.Spec.NodeName, "proxy", "stats", "summary").DoRaw(ctx)
	if err != nil {
		return 0, err
	}
	var summary struct {
		Pods []struct {
			PodRef struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"podRef"`
			Containers []struct {
				Name   string `json:"name"`
				Memory struct {
					WorkingSetBytes uint64 `json:"workingSetBytes"`
				} `json:"memory"`
			} `json:"containers"`
		} `json:"pods"`
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		return 0, err
	}
	for _, p := range summary.Pods {
		if p.PodRef.Name != pod.Name || p.PodRef.Namespace != pod.Namespace {
			continue
		}
		for _, ctr := range p.Containers {
			if ctr.Name == "kap-sidecar" {
				return ctr.Memory.WorkingSetBytes, nil
			}
		}
	}
	return 0, fmt.Errorf("no sidecar in the summary of node %s", pod.Spec.NodeName)
}

func overheadReport(direct, governed []loadResult, idle, peak uint64) string {
	var b strings.Builder
	b.WriteString("| Request | Metric | Direct (ms) | Through the sidecar (ms) | Overhead (ms) |\n")
	b.WriteString("|---|---|---|---|---|\n")
	row := func(phase, metric string, d, g float64) {
		fmt.Fprintf(&b, "| %s | %s | %.2f | %.2f | %.2f |\n", phase, metric, d, g, g-d)
	}
	for i := range direct {
		d, g := direct[i], governed[i]
		if d.Phase == "load" {
			continue
		}
		row(d.Phase, "latency p50", d.Latency.P50, g.Latency.P50)
		row(d.Phase, "latency p99", d.Latency.P99, g.Latency.P99)
		if d.TTFT != nil && g.TTFT != nil {
			row(d.Phase, "time to first event p50", d.TTFT.P50, g.TTFT.P50)
			row(d.Phase, "time to first event p99", d.TTFT.P99, g.TTFT.P99)
		}
	}
	for i := range direct {
		if d, g := direct[i], governed[i]; d.Phase == "load" {
			fmt.Fprintf(&b, "\nWith %d concurrent unary requests: %.0f requests/s directly and %.0f through the sidecar; "+
				"latency p99 %.2f ms directly and %.2f ms through the sidecar.\n",
				d.Concurrency, d.RequestsPerSec, g.RequestsPerSec, d.Latency.P99, g.Latency.P99)
		}
	}
	fmt.Fprintf(&b, "\nSidecar working set: %.1f MiB idle, %.1f MiB peak under load.\n",
		float64(idle)/(1<<20), float64(peak)/(1<<20))
	return b.String()
}
