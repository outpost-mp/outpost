package main

import (
	"strings"
	"testing"
)

// What a git server says when it turns Outpost away is put into words a person can act on.
func TestGitRefusal(t *testing.T) {
	for _, c := range []struct {
		out        string
		token, key bool
		want       string
	}{
		{"fatal: could not read Username for 'https://example.local': terminal prompts disabled", false, false, "no token or SSH key"},
		{"fatal: could not read Username for 'https://example.local': terminal prompts disabled", true, false, "did not accept the token"},
		{"remote: Invalid username or token.\nfatal: Authentication failed for 'https://example.local/a.git/'", true, false, "did not accept the token"},
		{"remote: Write access to repository not granted.\nfatal: unable to access 'https://example.local/a.git/': The requested URL returned error: 403", true, false, "not allowed"},
		{"remote: Repository not found.\nfatal: repository 'https://example.local/a.git/' not found", true, false, "no repository at that address"},
		{"git@example.local: Permission denied (publickey).", false, true, "did not accept the SSH key"},
		{"fatal: unable to access 'https://example.local/a.git/': Could not resolve host: example.local", true, false, ""},
	} {
		got := gitRefusal(c.out, c.token, c.key)
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("gitRefusal(%q) = %q, want %q", c.out, got, c.want)
		}
	}
}
