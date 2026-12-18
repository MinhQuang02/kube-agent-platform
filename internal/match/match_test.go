package match

import "testing"

func TestGlob(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"", "", true},
		{"", "a", false},
		{"*", "", true},
		{"*", "anything/with/slashes", true},
		{"gpt-5*", "gpt-5", true},
		{"gpt-5*", "gpt-5-mini", true},
		{"gpt-5*", "gpt-4o", false},
		{"openai/*", "openai/meta-llama/Llama-3", true},
		{"*/delete_*", "github/delete_repo", true},
		{"*/delete_*", "github/create_issue", false},
		{"claude-?-sonnet", "claude-4-sonnet", true},
		{"claude-?-sonnet", "claude-45-sonnet", false},
		{"a*b*c", "aXXbYYc", true},
		{"a*b*c", "aXXbYY", false},
		{"exact", "exact", true},
		{"exact", "Exact", false},
		{"**", "x", true},
	}
	for _, tt := range tests {
		if got := Glob(tt.pattern, tt.name); got != tt.want {
			t.Errorf("Glob(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestHost(t *testing.T) {
	tests := []struct {
		pattern, host string
		want          bool
	}{
		{"pypi.org", "pypi.org", true},
		{"pypi.org", "PyPI.org.", true},
		{"pypi.org", "files.pypi.org", false},
		{"*.example.com", "api.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "badexample.com", false},
		{"*.example.com", ".example.com", false},
	}
	for _, tt := range tests {
		if got := Host(tt.pattern, tt.host); got != tt.want {
			t.Errorf("Host(%q, %q) = %v, want %v", tt.pattern, tt.host, got, tt.want)
		}
	}
}

func TestAny(t *testing.T) {
	if !AnyGlob([]string{"x", "gpt-*"}, "gpt-5") {
		t.Error("AnyGlob should match the second pattern")
	}
	if AnyGlob(nil, "gpt-5") {
		t.Error("AnyGlob with no patterns should not match")
	}
	if !AnyHost([]string{"a.com", "*.b.com"}, "x.b.com") {
		t.Error("AnyHost should match the wildcard pattern")
	}
}
