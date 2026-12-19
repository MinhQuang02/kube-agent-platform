// Command mockllm is an OpenAI-compatible model server for end-to-end tests.
// It accepts only requests that carry the expected API key, so a successful
// call through the sidecar proves that the platform injected the credential.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	expected := os.Getenv("EXPECTED_API_KEY")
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
		log.Printf("served a completion for model %s (stream=%v)", req.Model, req.Stream)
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
	srv := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
