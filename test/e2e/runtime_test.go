//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// TestRuntimeEvents checks that the process executions, network connections
// and file accesses that Tetragon observes in the pod of a task agent are
// recorded in the agent's run. It needs Tetragon and the node agent of
// config/tetragon, and runs only if KAP_E2E_TETRAGON is set.
func TestRuntimeEvents(t *testing.T) {
	if os.Getenv("KAP_E2E_TETRAGON") == "" {
		t.Skip("set KAP_E2E_TETRAGON to test runtime events with Tetragon")
	}
	ns := namespace(t)
	ctx := context.Background()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-credentials", Namespace: ns},
		StringData: map[string]string{"key": "not-a-real-secret"},
	}
	if err := c.Create(ctx, secret); err != nil {
		t.Fatal(err)
	}

	// The pause gives Tetragon time to learn the pod, so that the policy's
	// pod selector applies to the actions that follow.
	script := `sleep 5
cat /var/run/secrets/app/key >/dev/null
wget -q -T 3 -O /dev/null http://203.0.113.10/ || true
sleep 3
echo done`
	agentContainer := container(busyboxImage, "sh", "-c", script)
	agentContainer.VolumeMounts = []corev1.VolumeMount{{Name: "credentials", MountPath: "/var/run/secrets/app", ReadOnly: true}}
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "inspector", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode: kapv1alpha1.AgentModeTask,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{agentContainer},
					Volumes: []corev1.Volume{{Name: "credentials", VolumeSource: corev1.VolumeSource{
						Secret: &corev1.SecretVolumeSource{SecretName: secret.Name},
					}}},
				},
			}},
			Observability: &kapv1alpha1.ObservabilitySpec{PayloadCapture: kapv1alpha1.PayloadCaptureFull},
			Limits:        &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: 2 * time.Minute}},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "inspect", Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: agent.Name},
	}
	if err := c.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	var runID string
	eventually(t, "task to succeed", func(ctx context.Context) error {
		current := &kapv1alpha1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		if current.Status.Phase != kapv1alpha1.AgentTaskSucceeded || current.Status.RunID == "" {
			return fmt.Errorf("phase = %q, run = %q, message = %q", current.Status.Phase, current.Status.RunID, current.Status.Message)
		}
		runID = current.Status.RunID
		return nil
	})

	path := recordsAPI[len("https://kubernetes.default.svc"):] + "/namespaces/" + ns + "/agents/" + agent.Name + "/runs/" + runID
	eventually(t, "runtime events to be recorded in the run", func(ctx context.Context) error {
		raw, err := clientset.Discovery().RESTClient().Get().AbsPath(path).DoRaw(ctx)
		if err != nil {
			return err
		}
		run := &recordsv1alpha1.Run{}
		if err := json.Unmarshal(raw, run); err != nil {
			return err
		}
		return checkRuntimeEvents(run)
	})
}

func checkRuntimeEvents(run *recordsv1alpha1.Run) error {
	var exec, connect, file bool
	for i := range run.Steps {
		st := &run.Steps[i]
		if st.Kind.IsRuntime() && (st.Process == nil || st.Process.Container != "agent") {
			return fmt.Errorf("runtime event without the agent container's process: %+v", st)
		}
		switch st.Kind {
		case event.KindProcessExec:
			// Payload capture is Full, so arguments are recorded.
			exec = exec || strings.Contains(st.Process.Arguments, "wget")
		case event.KindNetworkConnect:
			connect = connect || (st.Host == "203.0.113.10" && st.Port == 80)
		case event.KindFileAccess:
			file = file || ((strings.HasPrefix(st.Path, "/var/run/secrets/app/") || strings.HasPrefix(st.Path, "/run/secrets/app/")) &&
				st.Operation == event.FileRead)
		}
	}
	if !exec || !connect || !file {
		return fmt.Errorf("execution %v, connection %v, file access %v; %d runtime events in %d steps",
			exec, connect, file, run.Summary.RuntimeEvents, len(run.Steps))
	}
	if run.Summary.RuntimeEvents < 3 {
		return fmt.Errorf("run summary counts %d runtime events", run.Summary.RuntimeEvents)
	}
	return nil
}
