// Command mockllm is an OpenAI-compatible model server, an MCP server at /mcp,
// an A2A agent at /a2a, an agent that calls tools at /assist, an identity
// provider at the path of OIDC_ISSUER if that is set, and an OTLP trace receiver
// for end-to-end tests. The
// model server accepts only requests that carry the expected API key, so a
// successful call through the sidecar proves that the platform injected the
// credential. The receiver logs every span it receives as a JSON line, and
// /webhook logs every notification it receives. A sink on port 9999 logs every
// UDP datagram and TCP connection it receives, for tests of traffic that must
// not leave a pod.
package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"
)

func main() {
	expected := os.Getenv("EXPECTED_API_KEY")
	// Load tests turn off the log line of every completion.
	quiet := os.Getenv("QUIET") != ""
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expected {
			log.Print("rejected a request without the expected credential")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid API key","type":"invalid_request_error"}}`))
			return
		}
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !quiet {
			log.Printf("served a completion for model %s (stream=%v)", req.Model, req.Stream)
		}
		usage := `{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}`
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, chunk := range []string{
				`{"choices":[{"index":0,"delta":{"content":"mock-"}}]}`,
				`{"choices":[{"index":0,"delta":{"content":"completion"}}]}`,
				`{"choices":[],"usage":` + usage + `}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
				w.(http.Flusher).Flush()
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"mock","object":"chat.completion","model":%q,`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"mock-completion"},"finish_reason":"stop"}],"usage":%s}`,
			req.Model, usage)
	})
	mux.HandleFunc("POST /v1/traces", receiveTraces)
	mux.HandleFunc("POST /webhook", receiveWebhook)
	mux.HandleFunc("POST /mcp", serveMCP)
	mux.HandleFunc("GET /.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, agentCard)
	})
	mux.HandleFunc("POST /a2a", serveA2A)
	mux.HandleFunc("POST /assist", serveAssistant)
	mux.HandleFunc("GET /converse", serveConversation)
	if issuer := os.Getenv("OIDC_ISSUER"); issuer != "" {
		if err := serveOIDC(mux, issuer); err != nil {
			log.Fatal(err)
		}
	}
	go sink(":9999")
	srv := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// span is the logged form of a received span.
type span struct {
	Name          string            `json:"otlpSpan"`
	Service       string            `json:"service"`
	TraceID       string            `json:"traceId"`
	SpanID        string            `json:"spanId"`
	ParentSpanID  string            `json:"parentSpanId,omitempty"`
	StatusCode    string            `json:"status"`
	StatusMessage string            `json:"statusMessage,omitempty"`
	Attributes    map[string]string `json:"attributes"`
}

// receiveTraces accepts OTLP/HTTP trace exports in the protobuf encoding.
// webhook is a notification received at /webhook with its headers, logged as
// a line "WEBHOOK <json>".
type webhook struct {
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Signature string          `json:"signature"`
	Body      json.RawMessage `json:"body"`
}

func receiveWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || !json.Valid(body) {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	line, _ := json.Marshal(webhook{
		ID: r.Header.Get("X-Kap-Webhook-Id"), Timestamp: r.Header.Get("X-Kap-Webhook-Timestamp"),
		Signature: r.Header.Get("X-Kap-Webhook-Signature"), Body: body,
	})
	fmt.Printf("WEBHOOK %s\n", line)
	w.WriteHeader(http.StatusNoContent)
}

func receiveTraces(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req := &collectortrace.ExportTraceServiceRequest{}
	if err := proto.Unmarshal(body, req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, rs := range req.GetResourceSpans() {
		service := ""
		for _, kv := range rs.GetResource().GetAttributes() {
			if kv.GetKey() == "service.name" {
				service = value(kv.GetValue())
			}
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				out := span{
					Name: s.GetName(), Service: service,
					TraceID: hex.EncodeToString(s.GetTraceId()), SpanID: hex.EncodeToString(s.GetSpanId()),
					ParentSpanID: hex.EncodeToString(s.GetParentSpanId()),
					StatusCode:   s.GetStatus().GetCode().String(), StatusMessage: s.GetStatus().GetMessage(),
					Attributes: map[string]string{},
				}
				for _, kv := range s.GetAttributes() {
					out.Attributes[kv.GetKey()] = value(kv.GetValue())
				}
				line, _ := json.Marshal(out)
				fmt.Println(string(line))
			}
		}
	}
	resp, _ := proto.Marshal(&collectortrace.ExportTraceServiceResponse{})
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(resp)
}

func value(v *commonv1.AnyValue) string {
	switch x := v.GetValue().(type) {
	case *commonv1.AnyValue_StringValue:
		return x.StringValue
	case *commonv1.AnyValue_IntValue:
		return fmt.Sprint(x.IntValue)
	case *commonv1.AnyValue_DoubleValue:
		return fmt.Sprint(x.DoubleValue)
	case *commonv1.AnyValue_BoolValue:
		return fmt.Sprint(x.BoolValue)
	}
	return v.String()
}

// sink logs the datagrams and connections received on addr.
func sink(addr string) {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		buf := make([]byte, 2048)
		for {
			_, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			log.Printf("sink: udp datagram from %s", from)
		}
	}()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		log.Printf("sink: tcp connection from %s", conn.RemoteAddr())
		_ = conn.Close()
	}
}
