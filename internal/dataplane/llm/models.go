package llm

import (
	"encoding/json"
	"fmt"
)

// FilterModelList removes models that are not allowed from a model list
// response. Both APIs return the models in a "data" array of objects with an
// "id" field. Unknown fields are preserved.
func FilterModelList(body []byte, allowed func(model string) bool) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("invalid model list: %w", err)
	}
	raw, ok := doc["data"]
	if !ok {
		return body, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("invalid model list: %w", err)
	}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var m struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &m); err == nil && allowed(m.ID) {
			kept = append(kept, item)
		}
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	doc["data"] = encoded
	return json.Marshal(doc)
}
