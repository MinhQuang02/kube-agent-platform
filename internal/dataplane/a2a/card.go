package a2a

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Bindings that the proxy relays. Agent cards may offer others, such as gRPC.
func relayed(binding string) bool {
	return strings.EqualFold(binding, "JSONRPC") || strings.EqualFold(binding, "HTTP+JSON")
}

// CardRewriter points the interfaces of an agent card at the proxy, so that
// clients that take the endpoint of an agent from its card stay on it.
type CardRewriter struct {
	// Base is the agent's base URL.
	Base *url.URL
	// Proxy is the URL at which the proxy serves the agent.
	Proxy string
}

// Rewrite returns the card with rewritten interfaces. Interfaces of bindings
// that the proxy does not relay are removed, and so are the card's signatures,
// which no longer match it. Other fields are preserved.
func (c *CardRewriter) Rewrite(card []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(card, &doc); err != nil {
		return nil, fmt.Errorf("invalid agent card: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("invalid agent card: not an object")
	}
	delete(doc, "signatures")

	// Version 1.0 lists all interfaces in supportedInterfaces.
	if raw, ok := doc["supportedInterfaces"]; ok {
		_, encoded, err := c.interfaces(raw, "protocolBinding")
		if err != nil {
			return nil, err
		}
		doc["supportedInterfaces"] = encoded
	}
	// Earlier versions have a main interface, JSON-RPC unless
	// preferredTransport names another binding, and additional ones.
	var additional []map[string]json.RawMessage
	if raw, ok := doc["additionalInterfaces"]; ok {
		kept, encoded, err := c.interfaces(raw, "transport")
		if err != nil {
			return nil, err
		}
		additional, doc["additionalInterfaces"] = kept, encoded
	}
	if raw, ok := doc["url"]; ok {
		switch transport := text(doc["preferredTransport"]); {
		case transport == "" || relayed(transport):
			doc["url"] = c.rewrite(raw)
		case len(additional) > 0:
			doc["url"], doc["preferredTransport"] = additional[0]["url"], additional[0]["transport"]
		default:
			return nil, fmt.Errorf("the agent offers no interface that the platform relays, only %s", transport)
		}
	}
	return json.Marshal(doc)
}

// RewriteResult rewrites the card in the result of a JSON-RPC response.
// Responses without a result are returned unchanged.
func (c *CardRewriter) RewriteResult(response []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(response, &m); err != nil {
		return nil, fmt.Errorf("invalid JSON-RPC response: %w", err)
	}
	if _, ok := m["result"]; !ok {
		return response, nil
	}
	card, err := c.Rewrite(m["result"])
	if err != nil {
		return nil, err
	}
	m["result"] = card
	return json.Marshal(m)
}

func (c *CardRewriter) interfaces(raw json.RawMessage, bindingField string) ([]map[string]json.RawMessage, json.RawMessage, error) {
	var all []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, nil, fmt.Errorf("invalid interfaces in the agent card: %w", err)
	}
	kept := make([]map[string]json.RawMessage, 0, len(all))
	for _, i := range all {
		if relayed(text(i[bindingField])) {
			i["url"] = c.rewrite(i["url"])
			kept = append(kept, i)
		}
	}
	encoded, err := json.Marshal(kept)
	return kept, encoded, err
}

// rewrite returns the proxy's URL for the URL of an interface. Agents often
// advertise a public or a local address, so only the path is considered: below
// the base URL it is kept, and any other interface is taken to be served at the
// base URL itself.
func (c *CardRewriter) rewrite(raw json.RawMessage) json.RawMessage {
	rest := ""
	if u, err := url.Parse(text(raw)); err == nil {
		base := strings.TrimSuffix(c.Base.EscapedPath(), "/")
		if r, ok := strings.CutPrefix(u.EscapedPath(), base); ok && (r == "" || r[0] == '/') {
			rest = r
		}
	}
	encoded, _ := json.Marshal(strings.TrimSuffix(c.Proxy, "/") + rest)
	return encoded
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}
