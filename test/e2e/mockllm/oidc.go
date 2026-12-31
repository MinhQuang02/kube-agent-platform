package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/MinhQuang02/kube-agent-platform/internal/oidc/oidctest"
)

// Credentials of the client that exchanges tokens at the mock identity
// provider.
const (
	oidcClientID     = "agents"
	oidcClientSecret = "e2e-client-secret"
)

// serveOIDC serves an identity provider at the path of the issuer. Its /login
// path returns a token for the user and audience in the query, in place of the
// sign-in of a real provider. The provider refuses to exchange tokens for the
// audience "refused".
func serveOIDC(mux *http.ServeMux, issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil {
		return err
	}
	p, err := oidctest.New(issuer, oidcClientID, oidcClientSecret)
	if err != nil {
		return err
	}
	p.Refuse("refused", "invalid_target")
	mux.HandleFunc("GET "+u.Path+"/login", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		claims := map[string]any{"preferred_username": q.Get("name")}
		if groups := q.Get("groups"); groups != "" {
			claims["groups"] = strings.Split(groups, ",")
		}
		token, err := p.Token(q.Get("sub"), q.Get("aud"), claims)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, token)
	})
	mux.Handle(u.Path+"/", http.StripPrefix(u.Path, p))
	return nil
}

// serveAssistant is an agent that answers a request by calling a tool of a tool
// server, on behalf of the run of the request unless detached is set. It
// reports what it learned about its user, and the response to the tool call.
func serveAssistant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Server   string          `json:"server"`
		Tool     string          `json:"tool"`
		Args     json.RawMessage `json:"arguments"`
		Detached bool            `json:"detached"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Args == nil {
		req.Args = json.RawMessage(`{}`)
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": req.Tool, "arguments": req.Args}})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	runID := r.Header.Get("X-Kap-Run-Id")
	if req.Detached {
		runID = ""
	}
	endpoint := os.Getenv("KAP_MCP_" + strings.ToUpper(strings.ReplaceAll(req.Server, "-", "_")) + "_URL")
	answer, err := post(r, endpoint, runID, string(body))
	if err != nil {
		answer = "error: " + err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"user": r.Header.Get("X-Kap-User"), "authorization": r.Header.Get("Authorization"), "answer": answer,
	})
}
