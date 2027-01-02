package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

// fake returns text that looks like a credential. Its parts are joined here so that
// scanners do not report the source.
func fake(prefix string, n int) string {
	return prefix + strings.Repeat("a1B2", n/4+1)[:n]
}

func TestText(t *testing.T) {
	r, err := New(`\b\d{3}-\d{2}-\d{4}\b`, `[a-z.]+@example\.com`, `Z*`)
	if err != nil {
		t.Fatal(err)
	}
	jwt := fake("ey"+"J", 20) + "." + fake("", 30) + "." + fake("", 40)
	pem := "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIB\nAAAA\n-----END RSA " + "PRIVATE KEY-----"
	for _, tt := range []struct{ in, want string }{
		{"", ""},
		{"The quarterly report is ready.", "The quarterly report is ready."},
		{"key " + fake("gh"+"p_", 36) + " expired", "key [REDACTED] expired"},
		{"Incorrect API key provided: " + fake("sk"+"-proj-", 40) + ".", "Incorrect API key provided: [REDACTED]."},
		{"AKI" + "AIOSFODNN7EXAMPLE", "[REDACTED]"},
		{"token=" + jwt, "token=[REDACTED]"},
		{"before " + pem + " after", "before [REDACTED] after"},
		{"-----BEGIN " + "PRIVATE KEY-----\nMIIB", "[REDACTED]"},
		{"Authorization: Bearer " + fake("", 24), "Authorization: [REDACTED]"},
		{"curl -H 'X: bearer " + fake("", 24) + "'", "curl -H 'X: bearer [REDACTED]'"},
		{"Authorization: Basic dXNlcjpwYXNz", "Authorization: [REDACTED]"},
		{"Bearer authentication is required", "Bearer authentication is required"},
		{"postgres://app:hunter2@db:5432/shop", "postgres://app:[REDACTED]@db:5432/shop"},
		{"see https://example.com:8080/a@b", "see https://example.com:8080/a@b"},
		{"DB_PASSWORD=hunter2 DEBUG=1", "DB_PASSWORD=[REDACTED] DEBUG=1"},
		{`password: "two words", user: bob`, `password: [REDACTED], user: bob`},
		{"client_secret=abcd1234&grant_type=x", "client_secret=[REDACTED]&grant_type=x"},
		{"login --user bob --password hunter2 --verbose", "login --user bob --password [REDACTED] --verbose"},
		{"login --password-stdin file", "login --password-stdin file"},
		{"the password of bob", "the password of bob"},
		{"api-key := abc; x = 1", "api-key := [REDACTED]; x = 1"},
		{`header "X-Api-Key": 'a\'b' end`, `header "X-Api-Key": [REDACTED] end`},
		{`{\"password\": \"x\", broken`, `{\"password\": [REDACTED], broken`},
		{`secret="never closed`, `secret=[REDACTED]`},
		{"credentials: {", "credentials: {"},
		{"password:", "password:"},
		{"page_token=abc", "page_token=abc"},
		{"Forgot your password? Reset it.", "Forgot your password? Reset it."},
		{"max_tokens=4096", "max_tokens=4096"},
		{"SSN 123-45-6789 of jane.doe@example.com", "SSN [REDACTED] of [REDACTED]"},
	} {
		if got := r.Text(tt.in); got != tt.want {
			t.Errorf("Text(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestJSON(t *testing.T) {
	r, err := New(`\b4\d{15}\b`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, in, want string }{
		{"nothing to redact", `{ "amount": 1.50, "note": "<b>ok</b>" }`, `{ "amount": 1.50, "note": "<b>ok</b>" }`},
		{"names", `{"user":"bob","password":"x","apiKey":"y","X-Auth-Token":"z","pin_secret":1234}`,
			`{"X-Auth-Token":"[REDACTED]","apiKey":"[REDACTED]","password":"[REDACTED]","pin_secret":"[REDACTED]","user":"bob"}`},
		{"other tokens", `{"max_tokens":100,"nextPageToken":"abc","usage":{"total_tokens":5}}`, `{"max_tokens":100,"nextPageToken":"abc","usage":{"total_tokens":5}}`},
		{"values in a secret", `{"credentials":{"user":"bob","key":["a",1,true,null,""]}}`, `{"credentials":{"key":["[REDACTED]","[REDACTED]",true,null,""],"user":"[REDACTED]"}}`},
		{"patterns", `{"card":4111111111111111,"note":"card 4111111111111111","n":9007199254740993}`, `{"card":"[REDACTED]","n":9007199254740993,"note":"card [REDACTED]"}`},
		{"JSON in strings", `[{"function":{"arguments":"{\"password\":\"x\",\"note\":\"<a>\"}"}}]`, `[{"function":{"arguments":"{\"note\":\"<a>\",\"password\":\"[REDACTED]\"}"}}]`},
		{"text like JSON", `{"text":"[see password: hunter2]"}`, `{"text":"[see password: [REDACTED]"}`},
		{"escapes", `{"p\u0061ssword":"x"}`, `{"password":"[REDACTED]"}`},
		{"again", `{"password":"[REDACTED]"}`, `{"password":"[REDACTED]"}`},
		{"invalid", `{"password":`, ``},
		{"empty", ``, ``},
	} {
		if got := r.JSON(json.RawMessage(tt.in)); string(got) != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestInvalidPattern(t *testing.T) {
	if _, err := New(`(`); err == nil || !strings.Contains(err.Error(), "(") {
		t.Errorf("error = %v", err)
	}
}

func FuzzJSON(f *testing.F) {
	f.Add([]byte(`{"a":{"password":"b"},"c":["{\"token\":1}"]}`))
	r, err := New(`\d{4,}`)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		out := r.JSON(raw)
		if json.Valid(raw) != (len(out) > 0) && len(raw) > 0 {
			t.Fatalf("%q: %q", raw, out)
		}
		if len(out) > 0 && !json.Valid(out) {
			t.Fatalf("%q: invalid result %q", raw, out)
		}
	})
}

func BenchmarkJSON(b *testing.B) {
	message := strings.Repeat("The key question is which token budget the secret santa list needs. ", 15)
	messages := make([]map[string]string, 60)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": message}
	}
	raw, err := json.Marshal(map[string]any{"model": "m", "messages": messages})
	if err != nil {
		b.Fatal(err)
	}
	r := &Redactor{}
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		r.JSON(raw)
	}
}
