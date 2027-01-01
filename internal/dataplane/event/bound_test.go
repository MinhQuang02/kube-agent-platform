package event

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// fill sets all strings and integers below v.
func fill(v reflect.Value, text string, number int64) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(text)
	case reflect.Int, reflect.Int64:
		v.SetInt(number)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), text, number)
	case reflect.Struct:
		for i := range v.NumField() {
			// Matches name the platform's own resources.
			if v.Type().Field(i).IsExported() && v.Type().Field(i).Name != "Matches" {
				fill(v.Field(i), text, number)
			}
		}
	default:
	}
}

func visitStrings(v reflect.Value, path string, visit func(path, s string)) {
	switch v.Kind() {
	case reflect.String:
		visit(path, v.String())
	case reflect.Pointer:
		visitStrings(v.Elem(), path, visit)
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				visitStrings(v.Field(i), path+"."+f.Name, visit)
			}
		}
	default:
	}
}

func TestBoundCoversAllStrings(t *testing.T) {
	var s Step
	fill(reflect.ValueOf(&s).Elem(), "a\x00\xff"+strings.Repeat("é", 50_000), 1<<62)
	s.Bound()
	n := 0
	visitStrings(reflect.ValueOf(s), "Step", func(path, text string) {
		n++
		if len(text) > maxArguments || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			t.Errorf("%s is not bounded: %d bytes", path, len(text))
		}
	})
	if n < 30 {
		t.Fatalf("only %d strings were checked", n)
	}
	for _, v := range []int64{s.Usage.InputTokens, s.Usage.CostMicros, s.DurationMS} {
		if v != maxCount {
			t.Errorf("number = %d, want %d", v, maxCount)
		}
	}
	before := s
	s.Bound()
	if !reflect.DeepEqual(s, before) {
		t.Error("bounding a bounded step changes it")
	}
}

func TestBoundKeepsOrdinarySteps(t *testing.T) {
	s := Step{ID: "s1", RunID: "run-1", Kind: KindToolCall, Server: "tickets", Tool: "close", StatusCode: 200, DurationMS: 12,
		Usage:   &Usage{InputTokens: 10},
		Request: json.RawMessage(`{"a":"\ud83d\ude00 \\u0000 \u00e9"}`)}
	want := s
	usage := s.Usage
	s.Bound()
	if !reflect.DeepEqual(s, want) {
		t.Errorf("step = %+v, want it unchanged", s)
	}
	if s.Usage == usage {
		t.Error("the usage is changed in place, though others may hold it")
	}
}

func TestBoundIDsStayDifferent(t *testing.T) {
	long := strings.Repeat("x", 1000)
	a, b := BoundID(long+"a"), BoundID(long+"b")
	if a == b || len(a) != maxID || BoundID(long+"a") != a {
		t.Errorf("IDs = %q (%d bytes) and %q", a, len(a), b)
	}
}

func TestStorableJSON(t *testing.T) {
	for in, want := range map[string]string{
		``:                           ``,
		`{"a":"plain"}`:              `{"a":"plain"}`,
		`{"a":"x\u0000y"}`:           `{"a":"x` + "\ufffd" + `y"}`,
		`{"a\u0000":[1e5,"\u0000"]}`: `{"a` + "\ufffd" + `":[1e5,"` + "\ufffd" + `"]}`,
		`["\ud800"]`:                 `["` + "\ufffd" + `"]`,
		`["\udc00\ud800"]`:           `["` + "\ufffd\ufffd" + `"]`,
		`["\ud83d\ude00"]`:           `["\ud83d\ude00"]`,
		`["\\u0000"]`:                `["\\u0000"]`,
		`["\\\u0000"]`:               `["\\` + "\ufffd" + `"]`,
		`{"a":"\u0000"`:              ``,
		`{"n":12345678901234567890,"s":"\u0000"}`: `{"n":12345678901234567890,"s":"` + "\ufffd" + `"}`,
	} {
		if got := string(storableJSON(json.RawMessage(in))); got != want {
			t.Errorf("storableJSON(%s) = %s, want %s", in, got, want)
		}
	}
}
