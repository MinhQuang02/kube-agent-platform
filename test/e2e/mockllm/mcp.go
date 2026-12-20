package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// mcpTools are the tools of the mock MCP server.
const mcpTools = `[
{"name":"echo","description":"Returns its arguments.","inputSchema":{"type":"object"}},
{"name":"create_issue","description":"Creates an issue in a project.","inputSchema":{"type":"object","properties":{"project":{"type":"string"}}}},
{"name":"delete_repo","description":"Deletes a repository.","inputSchema":{"type":"object"}},
{"name":"whoami","description":"Returns the identity headers of the request.","inputSchema":{"type":"object"}}
]`

// serveMCP is a stateless MCP server over Streamable HTTP that answers with
// JSON. Its whoami tool returns the Authorization and X-Agent-Identity headers
// it received, so that tests can inspect the identity tokens of the platform.
func serveMCP(w http.ResponseWriter, r *http.Request) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var result any
	switch msg.Method {
	case "initialize":
		result = map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "mock-tools", "version": "1.0.0"},
		}
	case "tools/list":
		result = map[string]any{"tools": json.RawMessage(mcpTools)}
	case "tools/call":
		var text string
		switch msg.Params.Name {
		case "whoami":
			ids, _ := json.Marshal(map[string]string{
				"authorization": strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
				"identity":      r.Header.Get("X-Agent-Identity"),
			})
			text = string(ids)
		case "echo":
			args, _ := json.Marshal(msg.Params.Arguments)
			text = string(args)
		case "create_issue":
			text = fmt.Sprintf("created an issue in %v", msg.Params.Arguments["project"])
		case "delete_repo":
			text = "deleted the repository"
		default:
			writeRPC(w, msg.ID, nil, map[string]any{"code": -32602, "message": "unknown tool " + msg.Params.Name})
			return
		}
		result = map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": false}
	default:
		// Notifications have no response.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeRPC(w, msg.ID, result, nil)
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result, rpcErr any) {
	resp := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
