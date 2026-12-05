package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInGitDirSpellings(t *testing.T) {
	for _, p := range []string{".git", ".git/config", "a/.GIT/hooks/pre-commit", ".git./config", ".git /x", "GIT~1/config", "sub/git~2/x", ".git::$INDEX_ALLOCATION/config", "a\\.git\\config"} {
		if !inGitDir(p) {
			t.Errorf("inGitDir(%q) = false, want true", p)
		}
	}
	for _, p := range []string{".gitignore", ".github/workflows/ci.yml", "git/x", "a.git/x", "git~x/y", "src/.gitattributes"} {
		if inGitDir(p) {
			t.Errorf("inGitDir(%q) = true, want false", p)
		}
	}
}

func TestPathParamUsesRouterSegments(t *testing.T) {
	if got := pathParam("GET /api/tasks/{id}/file", "/api/tasks/a%2Fb/file", "id"); got != "a/b" {
		t.Errorf("got %q, want a/b", got)
	}
	if got := pathParam("GET /api/tasks/{id}", "/api/tasks/t1", "id"); got != "t1" {
		t.Errorf("got %q", got)
	}
}

func TestGitEnvPlainUserGetsNoAccountIdentity(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HOME=/home/admin", "SSH_AUTH_SOCK=/run/agent.sock", "GIT_ASKPASS=/usr/bin/helper", "https_proxy=http://192.0.2.9:3128", "SECRET_THING=x"}
	dir := t.TempDir()
	env := gitEnv(base, dir, "", "", "", false)
	has := func(env []string, want string) bool {
		for _, kv := range env {
			if kv == want || (strings.HasSuffix(want, "=*") && strings.HasPrefix(kv, strings.TrimSuffix(want, "*"))) {
				return true
			}
		}
		return false
	}
	for _, gone := range []string{"SSH_AUTH_SOCK=*", "SECRET_THING=*", "HOME=/home/admin", "GIT_ASKPASS=/usr/bin/helper"} {
		if has(env, gone) {
			t.Errorf("plain user's git sees %s", gone)
		}
	}
	for _, want := range []string{"PATH=/usr/bin", "https_proxy=http://192.0.2.9:3128", "HOME=" + filepath.Join(dir, ".githome"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"} {
		if !has(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{"IdentityFile=none", "IdentityAgent=none", "IdentitiesOnly=yes", "=core.hooksPath", "=credential.helper", "=core.fsmonitor"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in the git environment", want)
		}
	}
	// With the project's own key: that key and nothing else.
	joined = strings.Join(gitEnv(base, dir, "", "", "/tmp/k", false), "\n")
	if !strings.Contains(joined, "-i /tmp/k") || !strings.Contains(joined, "IdentityAgent=none") || strings.Contains(joined, "IdentityFile=none") {
		t.Errorf("key case wrong: %s", joined)
	}
	// A token becomes a header, and the config count matches the keys.
	env = gitEnv(base, dir, "", "tok", "", false)
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_CONFIG_KEY_") {
			n++
		}
	}
	if !has(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)) || n != 4 {
		t.Errorf("config count does not match %d keys", n)
	}
	// An admin's project keeps the account's environment but still runs no hooks.
	joined = strings.Join(gitEnv(base, dir, "", "", "", true), "\n")
	if !strings.Contains(joined, "SSH_AUTH_SOCK=/run/agent.sock") || !strings.Contains(joined, "=core.hooksPath") || strings.Contains(joined, "IdentityFile=none") {
		t.Errorf("admin case wrong: %s", joined)
	}
}
