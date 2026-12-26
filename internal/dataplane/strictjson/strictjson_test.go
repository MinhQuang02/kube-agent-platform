package strictjson

import (
	"encoding/json"
	"testing"
)

type message struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Tokens int64           `json:"max_tokens"`
}

func TestUnmarshal(t *testing.T) {
	var m message
	if err := Unmarshal([]byte(` {"method":"a","other":{"METHOD":"b"},"params":{"x":1,"X":2},"max_tokens":5} `), &m); err != nil {
		t.Fatal(err)
	}
	if m.Method != "a" || string(m.Params) != `{"x":1,"X":2}` || m.Tokens != 5 {
		t.Errorf("message = %+v", m)
	}
	m = message{}
	if err := Unmarshal([]byte(`{"METHOD":"a"}`), &m); err != nil || m.Method != "a" {
		t.Errorf("a single name of other case: %+v, %v", m, err)
	}
	var list []message
	if err := Unmarshal([]byte(`[{"method":"a"},{"method":"b"}]`), &list); err != nil || len(list) != 2 {
		t.Errorf("array: %+v, %v", list, err)
	}

	if err := Unmarshal([]byte(`{"method":"cut \ud83d"}`), &m); err != nil {
		t.Errorf("an unpaired surrogate: %v", err)
	}

	for name, doc := range map[string]string{
		"repeated name":                    `{"method":"a","method":"b"}`,
		"repeated name with escapes":       `{"method":"a","m\u0065thod":"b"}`,
		"repeated name of an extra field":  `{"method":"a","x":1,"x":2}`,
		"repeated name in a raw value":     `{"method":"a","params":{"x":1,"x":2}}`,
		"repeated name in a skipped value": `{"method":"a","other":[{"x":1,"x":2}]}`,
		"name of other case":               `{"method":"a","METHOD":"b"}`,
		"name of other case first":         `{"Method":"b","method":"a"}`,
		"name with a letter that folds":    `{"max_tokens":1,"max_to` + "\u212a" + `ens":2}`,
		"invalid UTF-8":                    "{\"method\":\"\xff\"}",
		"trailing data":                    `{"method":"a"}{"method":"b"}`,
		"byte order mark":                  "\ufeff" + `{"method":"a"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var m message
			if err := Unmarshal([]byte(doc), &m); err == nil {
				t.Errorf("Unmarshal() accepted %s as %+v", doc, m)
			}
		})
	}
}

func TestCheckNames(t *testing.T) {
	if err := CheckNames(map[string]any{"project": "OPS", "projects": 1, "nested": map[string]any{"a": 1, "A": 2}}); err != nil {
		t.Errorf("CheckNames() error = %v", err)
	}
	if err := CheckNames(nil); err != nil {
		t.Errorf("CheckNames(nil) error = %v", err)
	}
	for _, object := range []map[string]any{{"project": "OPS", "Project": "HR"}, {"task": 1, "tas\u212a": 2}, {"s": 1, "\u017f": 2}} {
		if err := CheckNames(object); err == nil {
			t.Errorf("CheckNames(%v) = nil", object)
		}
	}
}
