// Package nodeagent implements the node agent, which reads the events that
// Tetragon exports on a node, keeps those of governed pods and reports them to
// the server as runtime events.
package nodeagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// Kernel functions of the TracingPolicy whose kprobe events are converted.
const (
	FuncTCPConnect     = "tcp_connect"
	FuncFilePermission = "security_file_permission"
)

// Permission mask bits of security_file_permission.
const (
	mayWrite  = 0x2
	mayAppend = 0x8
)

// maxArguments caps the recorded arguments of a process.
const maxArguments = 4096

// Parser converts lines of Tetragon's JSON export into runtime events of
// governed pods.
type Parser struct {
	// PolicyName is the TracingPolicy whose kprobe events are converted;
	// kprobe events of other policies are ignored.
	PolicyName string
	// SkipContainers are containers whose events are ignored, such as the
	// platform's own containers in governed pods.
	SkipContainers []string
}

var agentLabel = []byte(`"` + kapv1alpha1.LabelAgent + `"`)

// tetragonEvent holds the fields used from an exported event. Tetragon
// exports events in protobuf JSON with the field names of the protobuf
// definitions.
type tetragonEvent struct {
	ProcessExec *struct {
		Process *tetragonProcess `json:"process"`
		Parent  *tetragonProcess `json:"parent"`
	} `json:"process_exec"`
	ProcessKprobe *struct {
		Process      *tetragonProcess `json:"process"`
		Parent       *tetragonProcess `json:"parent"`
		FunctionName string           `json:"function_name"`
		PolicyName   string           `json:"policy_name"`
		Args         []kprobeArg      `json:"args"`
	} `json:"process_kprobe"`
	Time time.Time `json:"time"`
}

type tetragonProcess struct {
	ExecID    string       `json:"exec_id"`
	PID       uint32       `json:"pid"`
	UID       uint32       `json:"uid"`
	Cwd       string       `json:"cwd"`
	Binary    string       `json:"binary"`
	Arguments string       `json:"arguments"`
	Pod       *tetragonPod `json:"pod"`
}

type tetragonPod struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Labels    map[string]string `json:"pod_labels"`
	Container *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"container"`
}

type kprobeArg struct {
	SockArg *struct {
		Daddr string `json:"daddr"`
		Dport uint32 `json:"dport"`
	} `json:"sock_arg"`
	FileArg *struct {
		Path string `json:"path"`
	} `json:"file_arg"`
	IntArg *int64 `json:"int_arg"`
}

// Parse converts a line. It returns false for lines that are not events of
// governed pods or that are not converted, and an error for malformed lines
// of governed pods.
func (p *Parser) Parse(line []byte) (event.RuntimeEvent, bool, error) {
	// Most events are of other pods; skipping them before decoding keeps the
	// cost per event low.
	if !bytes.Contains(line, agentLabel) {
		return event.RuntimeEvent{}, false, nil
	}
	var te tetragonEvent
	if err := json.Unmarshal(line, &te); err != nil {
		return event.RuntimeEvent{}, false, err
	}
	var ev event.RuntimeEvent
	var proc, parent *tetragonProcess
	switch {
	case te.ProcessExec != nil:
		proc, parent = te.ProcessExec.Process, te.ProcessExec.Parent
		ev.Kind = event.KindProcessExec
	case te.ProcessKprobe != nil:
		k := te.ProcessKprobe
		if k.PolicyName != p.PolicyName {
			return event.RuntimeEvent{}, false, nil
		}
		proc, parent = k.Process, k.Parent
		if !kprobeTarget(&ev, k.FunctionName, k.Args) {
			return event.RuntimeEvent{}, false, nil
		}
	default:
		return event.RuntimeEvent{}, false, nil
	}
	if proc == nil || proc.Pod == nil || proc.Pod.Labels[kapv1alpha1.LabelAgent] == "" {
		return event.RuntimeEvent{}, false, nil
	}
	pod := proc.Pod
	ev.Namespace, ev.Pod = pod.Namespace, pod.Name
	if pod.Container != nil {
		ev.ContainerID, ev.Process.Container = pod.Container.ID, pod.Container.Name
	}
	if slices.Contains(p.SkipContainers, ev.Process.Container) {
		return event.RuntimeEvent{}, false, nil
	}
	ev.Time = te.Time
	ev.Process.Binary = proc.Binary
	ev.Process.Arguments = truncate(proc.Arguments, maxArguments)
	ev.Process.PID, ev.Process.UID, ev.Process.Cwd = proc.PID, proc.UID, proc.Cwd
	if parent != nil {
		ev.Process.Parent = parent.Binary
	}
	ev.ID = eventID(proc.ExecID, &ev)
	return ev, true, nil
}

// kprobeTarget sets the kind and target of a kprobe event and reports
// whether the event is converted.
func kprobeTarget(ev *event.RuntimeEvent, function string, args []kprobeArg) bool {
	switch function {
	case FuncTCPConnect:
		if len(args) < 1 || args[0].SockArg == nil {
			return false
		}
		addr, err := netip.ParseAddr(args[0].SockArg.Daddr)
		// Connections to the loopback interface are the agent's requests to
		// its sidecar.
		if err != nil || addr.IsLoopback() {
			return false
		}
		ev.Kind = event.KindNetworkConnect
		ev.Host, ev.Port = addr.Unmap().String(), int(args[0].SockArg.Dport)
		return true
	case FuncFilePermission:
		if len(args) < 2 || args[0].FileArg == nil || args[1].IntArg == nil || args[0].FileArg.Path == "" {
			return false
		}
		ev.Kind = event.KindFileAccess
		ev.Path = args[0].FileArg.Path
		ev.Operation = event.FileRead
		if *args[1].IntArg&(mayWrite|mayAppend) != 0 {
			ev.Operation = event.FileWrite
		}
		return true
	}
	return false
}

// eventID derives the ID of an event from its process and content, so that
// an event read twice, such as after a restart, has the same ID.
func eventID(execID string, ev *event.RuntimeEvent) string {
	h := sha256.New()
	for _, part := range []string{
		execID, string(ev.Kind), ev.Time.UTC().Format(time.RFC3339Nano), ev.Namespace, ev.Pod,
		ev.Host, strconv.Itoa(ev.Port), ev.Path, ev.Operation,
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "rt-" + hex.EncodeToString(h.Sum(nil)[:12])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut at a rune boundary.
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
