package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

// serveConversation is an agent that does not pass the run of a request on to its
// model calls, like agents of frameworks that offer no way to do so. It makes as
// many calls as the query parameter "calls" tells, one after the other with a
// pause of "pause" before each, and answers with their status codes. With the
// parameter "rename", every call names a run of its own, as a compromised agent
// might to obtain new allowances.
func serveConversation(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	calls, _ := strconv.Atoi(q.Get("calls"))
	pause, _ := time.ParseDuration(q.Get("pause"))
	codes := []int{}
	for i := range calls {
		time.Sleep(pause)
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, os.Getenv("OPENAI_BASE_URL")+"/chat/completions",
			bytes.NewBufferString(`{"model":"mock-1","messages":[{"role":"user","content":"hello"}]}`))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if q.Has("rename") {
			req.Header.Set("X-Kap-Run-Id", fmt.Sprintf("renamed-%d", i))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(codes)
}
