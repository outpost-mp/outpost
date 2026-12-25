package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Which query values of an address are taken for a key: by their name, or because they look like one.
func TestWhatLooksLikeAKeyInAnAddress(t *testing.T) {
	for _, c := range []struct {
		name, value string
		key         bool
	}{
		{"api_key", "x", true}, {"X-Signature", "x", true}, {"authuser", "x", true}, {"AccessId", "x", true}, {"code", "x", true},
		{"passcode", "x", true}, {"pwd", "x", true}, {"session", "x", true}, {"jwt", "x", true}, {"token", "x", true},
		{"id", "abcdefgh12345678", true}, {"id", "ABCDEFGH12345678", true}, {"id", "zzzzzzzzzzzzzzz0", true}, {"id", "ZZZZZZZZZZZZZZZ9", true}, {"id", "aaaaaaaaaaaaaaa9", true}, {"id", "AAAAAAAAAAAAAAA9", true},
		{"id", "abcdefgh1234567", false}, {"id", "abcdefghijklmnop", false}, {"id", "1234567890123456", false},
		{"dir", "/home/admin/files2024", false}, {"q", "the year 2024 in review", false}, {"dir", `c:\files\year2024`, false},
		{"version", "2025-06-18", false}, {"workspace", "engineering", false},
	} {
		if got := keyLike(c.name, c.value); got != c.key {
			t.Errorf("?%s=%s: %v, want %v", c.name, c.value, got, c.key)
		}
	}
	if got := addrSecrets("https://admin:hunter22@example.local/x?q=boats&token=t0k3n"); !reflect.DeepEqual(got, []string{"hunter22", "t0k3n"}) {
		t.Errorf("the keys of an address: %q", got)
	}
	if got := addrSecrets("https://admin@example.local/x?q=boats"); got != nil {
		t.Errorf("an address without a key: %q", got)
	}
	if got := addrSecrets("http://[::1"); got != nil {
		t.Errorf("no address at all: %q", got)
	}
}

// Every way a service may repeat a login is looked for, and nothing so short that hiding it would only damage text.
func TestFormsOfALogin(t *testing.T) {
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(`admin:pa"ss/wo+rd`))
	forms := secretForms(basic, "short", " Bearer  abcdef ")
	for _, want := range []string{basic, basic[6:], `admin:pa"ss/wo+rd`, `pa"ss/wo+rd`, `pa\"ss/wo+rd`, url.QueryEscape(`pa"ss/wo+rd`), base64.RawURLEncoding.EncodeToString([]byte(`pa"ss/wo+rd`)), "abcdef"} {
		if !slices.Contains(forms, want) {
			t.Errorf("%q is not looked for", want)
		}
	}
	seen := map[string]bool{}
	for i, f := range forms {
		if seen[f] || len(f) < 6 || i > 0 && len(f) > len(forms[i-1]) {
			t.Errorf("form %d, %q: said twice, too short or out of order", i, f)
		}
		seen[f] = true
	}
	if got := secretForms("five5", "", "Basic !!!not-base64"); slices.Contains(got, "five5") || !slices.Contains(got, "!!!not-base64") {
		t.Errorf("forms %q", got)
	}
	if hasSecret("nothing here", forms) || !hasSecret("the key is abcdef.", forms) || hasSecret("text", nil) {
		t.Error("a text that holds a login, and one that does not")
	}
}

// An error keeps its cause when a login or an address is taken out of it, and is left alone when there is nothing to take out.
func TestErrorsWithoutTheirSecrets(t *testing.T) {
	forms := secretForms("sekret99")
	cause := fmt.Errorf("the server said sekret99: %w", io.ErrUnexpectedEOF)
	err := hideSecretsErr(cause, forms)
	if err.Error() != "the server said "+hiddenMark+": unexpected EOF" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("%v (the cause is kept: %v)", err, errors.Is(err, io.ErrUnexpectedEOF))
	}
	if err := hideSecretsErr(io.ErrUnexpectedEOF, forms); err != io.ErrUnexpectedEOF {
		t.Errorf("an error without a login was changed: %v", err)
	}
	if hideSecretsErr(nil, forms) != nil {
		t.Error("no error became one")
	}
	for addr, want := range map[string]string{"https://example.local/hook/sekret99?x=1": "Post https://example.local: ", "/hook/sekret99": "Post the address: ", "http://exa mple/sekret99": "Post the address: "} {
		err := hideAddr(&url.Error{Op: "Post", URL: addr, Err: io.ErrUnexpectedEOF})
		if !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "sekret99") || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

// Text in JSON is cleaned whatever way it is written, and everything else in it stays byte for byte.
func TestLoginsInJSON(t *testing.T) {
	forms := secretForms("ab/cd+ef")
	for in, want := range map[string]string{
		`{"b":"ab/cd+ef","a":1.50}`:          `{"a":1.50,"b":"(hidden)"}`,
		`{"b":"ab\/cd\u002bef"}`:             `{"b":"(hidden)"}`,
		`\u0061 ab/cd+ef`:                    `\u0061 (hidden)`, // not JSON
		`["ab/cd+ef",["ab/cd+ef"],null,"x"]`: `["(hidden)",["(hidden)"],null,"x"]`,
		`{"b":  "nothing",  "a": 1.50}`:      `{"b":  "nothing",  "a": 1.50}`,
		``:                                   ``,
	} {
		if got := string(hideSecretsJSON(json.RawMessage(in), forms)); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if got := string(hideSecretsJSON(json.RawMessage(`{"b":  "a\/b"}`), nil)); got != `{"b":  "a\/b"}` {
		t.Errorf("nothing to hide, and yet: %s", got)
	}
}

// The logins a saved file holds are found at any depth, so that its second copy is brought up to date when one goes.
func TestLoginsOfASavedFile(t *testing.T) {
	never := ""
	for k := range exportedNever {
		never = k
	}
	got := secretValues([]byte(`{"a_enc":"one","list":[{"b_enc":"two","empty_enc":"","n_enc":5}],"deep":{"c":{"d_enc":"three","name":"plain"}},"` + never + `":"four"}`))
	if want := map[string]bool{"one": true, "two": true, "three": true, "four": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := secretValues([]byte("damaged")); got == nil || len(got) != 0 {
		t.Errorf("a damaged file: %v", got)
	}
}

// Which variables of the environment are logins, by their name, and which of them uv is given.
func TestLoginsInTheEnvironment(t *testing.T) {
	for name, want := range map[string]bool{"SSH_AUTH_SOCK": true, "KEY": true, "key": true, "AWS_KEY": true, "MY_KEYS": true, "NPM_AUTH": true, "GH_TOKEN": true, "DB_PASSWORD": true,
		"SESSION_COOKIE": true, "TOKENIZERS_PARALLELISM": false, "KEYBOARD": false, "HOME": false, "AUTHOR": false, "MONKEY": false} {
		if secretEnvName(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	got := envKeep([]string{"HOME=/root"}, []string{"UV_INDEX_X_PASSWORD=p", "UV_INDEX_X_USERNAME=u", "GH_TOKEN=t", "uv_index_y_password=q"}, "UV_INDEX_", "UV_")
	if want := []string{"HOME=/root", "UV_INDEX_X_PASSWORD=p", "uv_index_y_password=q"}; !slices.Equal(got, want) {
		t.Errorf("uv is given %q, want %q", got, want)
	}
}
