package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
)

const agentCard = `{"name":"mock agent","version":"1.0.0","description":"Answers or delegates.",
"supportedInterfaces":[{"url":"http://mock-agent.invalid/a2a","protocolBinding":"JSONRPC","protocolVersion":"1.0"}],
"capabilities":{},"skills":[],"defaultInputModes":["text/plain"],"defaultOutputModes":["text/plain"]}`

type a2aPart struct {
	Text string `json:"text"`
}

type a2aMessage struct {
	MessageID string    `json:"messageId"`
	Role      string    `json:"role"`
	Parts     []a2aPart `json:"parts"`
}

// serveA2A is an A2A agent with the JSON-RPC binding. It delegates the message
// to the agent whose endpoint is in the environment variable that
// A2A_DELEGATE_TO names, and otherwise answers it with a model call. The
// message "loop" is delegated to A2A_LOOP_TO instead. Outbound requests carry
// the run ID of the inbound request, as an instrumented agent's would. The
// answer starts with the caller and the user that the platform reported.
func serveA2A(w http.ResponseWriter, r *http.Request) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Message a2aMessage `json:"message"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if msg.Method != "SendMessage" || len(msg.Params.Message.Parts) == 0 {
		writeRPC(w, msg.ID, nil, map[string]any{"code": -32601, "message": "unsupported method " + msg.Method})
		return
	}
	text := msg.Params.Message.Parts[0].Text
	peer := os.Getenv(os.Getenv("A2A_DELEGATE_TO"))
	if text == "loop" {
		peer = os.Getenv(os.Getenv("A2A_LOOP_TO"))
	}
	runID := r.Header.Get("X-Kap-Run-Id")
	var url, body string
	if peer != "" {
		url = peer + "/a2a"
		b, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "SendMessage",
			"params": map[string]any{"message": a2aMessage{MessageID: "m-" + runID, Role: "ROLE_USER", Parts: []a2aPart{{Text: text}}}},
		})
		body = string(b)
	} else {
		url = os.Getenv("OPENAI_BASE_URL") + "/chat/completions"
		body = `{"model":"mock-1","messages":[{"role":"user","content":"hello"}]}`
	}
	answer, err := post(r, url, runID, body)
	if err != nil {
		answer = "error: " + err.Error()
	}
	writeRPC(w, msg.ID, map[string]any{"message": a2aMessage{
		MessageID: "answer-" + runID, Role: "ROLE_AGENT",
		Parts: []a2aPart{{Text: fmt.Sprintf("[caller=%s user=%s] %s", r.Header.Get("X-Kap-Caller"), r.Header.Get("X-Kap-User"), answer)}},
	}}, nil)
}

func post(r *http.Request, url, runID, body string) (string, error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewBufferString(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Kap-Run-Id", runID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), err
}
