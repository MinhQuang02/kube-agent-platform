package nodeagent

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

const testTime = "2026-12-19T10:00:00.123456789Z"

// compact removes the line breaks and indentation of a JSON fixture, since
// every exported event is one line.
var compact = strings.NewReplacer("\n", "", "\t", "").Replace

func process(pod, container, binary, args string, labels string) string {
	return compact(fmt.Sprintf(`{"exec_id":"ZXhlYy0%s","pid":15227,"uid":1000,"cwd":"/work","binary":%q,"arguments":%q,
		"flags":"execve clone","start_time":"2026-12-19T09:59:59Z","auid":4294967295,
		"pod":{"namespace":"team-a","name":%q,"container":{"id":"containerd://%s-id","name":%q,
		"image":{"id":"docker.io/library/python@sha256:0","name":"python:3.13"},"start_time":"2026-12-19T09:59:00Z","pid":14},
		"pod_labels":{%s},"workload":"builder","workload_kind":"Job"},"docker":"abc","parent_exec_id":"cGFyZW50","tid":15227}`,
		binary, binary, args, pod, container, container, labels))
}

const governed = `"kap.dev/agent":"builder","app":"builder"`

func execLine(pod, container, binary, args string) string {
	parent := process(pod, container, "/bin/sh", "-c run", governed)
	return `{"process_exec":{"process":` + process(pod, container, binary, args, governed) + `,"parent":` + parent +
		`},"node_name":"node-1","time":"` + testTime + `"}`
}

func kprobeLine(policy, function, args string) string {
	return `{"process_kprobe":{"process":` + process("builder-x", "agent", "/usr/bin/python3", "agent.py", governed) +
		`,"parent":` + process("builder-x", "agent", "/bin/sh", "", governed) + `,"function_name":"` + function +
		`","args":[` + args + `],"action":"KPROBE_ACTION_POST","policy_name":"` + policy +
		`","return_action":"KPROBE_ACTION_POST"},"node_name":"node-1","time":"` + testTime + `"}`
}

func connectArgs(daddr string, dport int) string {
	return compact(fmt.Sprintf(`{"sock_arg":{"family":"AF_INET","type":"SOCK_STREAM","protocol":"IPPROTO_TCP","saddr":"10.244.0.12",
		"daddr":%q,"sport":40112,"dport":%d,"cookie":"18446618","state":"TCP_SYN_SENT"}}`, daddr, dport))
}

func fileArgs(path string, mask int) string {
	return fmt.Sprintf(`{"file_arg":{"path":%q,"permission":"-rw-r--r--"}},{"int_arg":%d}`, path, mask)
}

func testParser() *Parser {
	return &Parser{PolicyName: "kap-agent-runtime", SkipContainers: []string{"kap-sidecar", "kap-init"}}
}

func mustParse(t *testing.T, line string) event.RuntimeEvent {
	t.Helper()
	ev, ok, err := testParser().Parse([]byte(line))
	if err != nil || !ok {
		t.Fatalf("Parse = %v, %v", ok, err)
	}
	return ev
}

func TestParseProcessExec(t *testing.T) {
	ev := mustParse(t, execLine("builder-x", "agent", "/usr/bin/curl", "https://example.com"))
	want := event.RuntimeEvent{
		ID: ev.ID, Kind: event.KindProcessExec, Namespace: "team-a", Pod: "builder-x", ContainerID: "containerd://agent-id",
		Process: event.Process{Container: "agent", Binary: "/usr/bin/curl", Arguments: "https://example.com", PID: 15227,
			UID: 1000, Cwd: "/work", Parent: "/bin/sh"},
	}
	ts, _ := time.Parse(time.RFC3339Nano, testTime)
	want.Time = ts
	if ev != want {
		t.Errorf("event = %+v\nwant    %+v", ev, want)
	}
	if !strings.HasPrefix(ev.ID, "rt-") || len(ev.ID) != 27 {
		t.Errorf("ID = %q", ev.ID)
	}
	if again := mustParse(t, execLine("builder-x", "agent", "/usr/bin/curl", "https://example.com")); again.ID != ev.ID {
		t.Errorf("ID of the same event differs: %s and %s", ev.ID, again.ID)
	}
	if other := mustParse(t, execLine("builder-x", "agent", "/usr/bin/wget", "")); other.ID == ev.ID {
		t.Errorf("different events share ID %s", ev.ID)
	}
}

func TestParseNetworkConnect(t *testing.T) {
	ev := mustParse(t, kprobeLine("kap-agent-runtime", FuncTCPConnect, connectArgs("203.0.113.7", 443)))
	if ev.Kind != event.KindNetworkConnect || ev.Host != "203.0.113.7" || ev.Port != 443 {
		t.Errorf("event = %+v", ev)
	}
	if ev.Process.Binary != "/usr/bin/python3" || ev.Process.Parent != "/bin/sh" {
		t.Errorf("process = %+v", ev.Process)
	}
	mapped := mustParse(t, kprobeLine("kap-agent-runtime", FuncTCPConnect, connectArgs("::ffff:198.51.100.1", 80)))
	if mapped.Host != "198.51.100.1" {
		t.Errorf("IPv4-mapped address = %s", mapped.Host)
	}
}

func TestParseFileAccess(t *testing.T) {
	for mask, want := range map[int]string{4: event.FileRead, 2: event.FileWrite, 8: event.FileWrite, 6: event.FileWrite} {
		ev := mustParse(t, kprobeLine("kap-agent-runtime", FuncFilePermission, fileArgs("/etc/shadow", mask)))
		if ev.Kind != event.KindFileAccess || ev.Path != "/etc/shadow" || ev.Operation != want {
			t.Errorf("mask %d: event = %+v", mask, ev)
		}
	}
}

func TestParseIgnoredLines(t *testing.T) {
	ungoverned := strings.ReplaceAll(execLine("web", "app", "/bin/ls", ""), governed, `"app":"web"`)
	tests := map[string]string{
		"ungoverned pod":       ungoverned,
		"other policy":         kprobeLine("other", FuncTCPConnect, connectArgs("203.0.113.7", 443)),
		"other function":       kprobeLine("kap-agent-runtime", "sys_write", `{"int_arg":1}`),
		"loopback connection":  kprobeLine("kap-agent-runtime", FuncTCPConnect, connectArgs("127.0.0.1", 15001)),
		"IPv6 loopback":        kprobeLine("kap-agent-runtime", FuncTCPConnect, connectArgs("::1", 15001)),
		"missing socket":       kprobeLine("kap-agent-runtime", FuncTCPConnect, `{"int_arg":1}`),
		"missing mask":         kprobeLine("kap-agent-runtime", FuncFilePermission, `{"file_arg":{"path":"/etc/shadow"}}`),
		"sidecar container":    execLine("builder-x", "kap-sidecar", "/kap-sidecar", ""),
		"init container":       execLine("builder-x", "kap-init", "/kap-init", ""),
		"process exit":         `{"process_exit":{"process":` + process("builder-x", "agent", "/bin/ls", "", governed) + `},"time":"` + testTime + `"}`,
		"malformed ungoverned": `{"process_exec":`,
	}
	for name, line := range tests {
		t.Run(name, func(t *testing.T) {
			ev, ok, err := testParser().Parse([]byte(line))
			if ok || err != nil {
				t.Errorf("Parse = %+v, %v, %v", ev, ok, err)
			}
		})
	}
	if _, _, err := testParser().Parse([]byte(`{"process_exec":{"kap.dev/agent"`)); err == nil {
		t.Error("malformed line of a governed pod parsed without an error")
	}
}

func TestParseTruncatesArguments(t *testing.T) {
	args := strings.Repeat("a", maxArguments-1) + "é tail"
	ev := mustParse(t, execLine("builder-x", "agent", "/bin/echo", args))
	if len(ev.Process.Arguments) != maxArguments-1 {
		t.Errorf("arguments truncated to %d bytes", len(ev.Process.Arguments))
	}
}
