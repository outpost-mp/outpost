package main

// Helpers that keep secrets out of what Outpost shows, logs, stores as an error or hands to a program it starts.
// testing/e2e/leaks.py plants a made-up secret in every place that takes one and fails when one turns up anywhere
// it must not be; leaks_test.go checks these helpers and the places that must call them.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
)

// addrHidden is a failed request whose address was cut down to its scheme and host.
type addrHidden struct {
	op, host string
	err      error
}

func (e *addrHidden) Error() string { return e.op + " " + e.host + ": " + e.err.Error() }
func (e *addrHidden) Unwrap() error { return e.err }

// hideAddr takes the path, the query and any login out of the address a failed request names. Go's HTTP client
// puts the whole address into its error, and an address can be the secret itself (a webhook, a notification
// topic, a download link with a key, a connector with ?api_key=). The cause stays reachable with errors.As.
func hideAddr(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	host := "the address"
	if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
		host = u.Scheme + "://" + u.Host
	}
	return &addrHidden{op: ue.Op, host: host, err: hideAddr(ue.Err)}
}

const hiddenMark = "(hidden)"

// secretForms lists each value the way a careless service may repeat it: as typed, without a leading word
// ("Bearer xyz" also gives xyz), JSON-escaped, percent-encoded and base64-encoded. Values under 6 characters are
// left out: taking them out of text would damage it and hide nothing. Longest first, so a part never spoils the
// match of the whole.
func secretForms(vals ...string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if len(s) >= 6 && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, v := range vals {
		v = strings.TrimSpace(v)
		parts := []string{v}
		if _, rest, ok := strings.Cut(v, " "); ok {
			parts = append(parts, strings.TrimSpace(rest))
		}
		if strings.HasPrefix(v, "Basic ") { // a Basic login: user:password, and the password alone
			if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v[6:])); err == nil {
				parts = append(parts, string(raw))
				if _, pw, ok := strings.Cut(string(raw), ":"); ok {
					parts = append(parts, pw)
				}
			}
		}
		for _, p := range parts {
			if len(p) < 6 {
				continue
			}
			add(p)
			if j, err := json.Marshal(p); err == nil {
				add(string(j[1 : len(j)-1]))
			}
			add(url.QueryEscape(p))
			add(url.PathEscape(p))
			for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
				add(enc.EncodeToString([]byte(p)))
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// addrSecrets are the parts of an address that can be a key: a password before the host, and the query values
// that look like one (keyLike).
func addrSecrets(raw string) []string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	var out []string
	if pw, ok := u.User.Password(); ok {
		out = append(out, pw)
	}
	for name, vs := range u.Query() {
		for _, v := range vs {
			if keyLike(name, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// keyLike reports whether a query value of an address is a key: its name says so, or it is long and mixes letters
// and digits. An ordinary value (?workspace=engineering, ?version=2025-06-18) is left alone, or that word would be
// cut out of everything the server answers.
func keyLike(name, v string) bool {
	if secretEnvName(name) {
		return true
	}
	n := strings.ToLower(name)
	for _, w := range []string{"key", "auth", "sig", "access", "code", "pass", "pwd", "session", "jwt"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	if len(v) < 16 || strings.ContainsAny(v, "/\\ ") {
		return false // short, or a folder, an address or a sentence
	}
	letters, digits := false, false
	for _, r := range v {
		letters = letters || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digits = digits || r >= '0' && r <= '9'
	}
	return letters && digits
}

func hasSecret(s string, forms []string) bool {
	for _, f := range forms {
		if strings.Contains(s, f) {
			return true
		}
	}
	return false
}

// hideSecrets replaces every form with "(hidden)".
func hideSecrets(s string, forms []string) string {
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, hiddenMark)
	}
	return s
}

// secretHidden is an error whose text held a secret. The cause stays reachable with errors.As.
type secretHidden struct {
	msg string
	err error
}

func (e *secretHidden) Error() string { return e.msg }
func (e *secretHidden) Unwrap() error { return e.err }

func hideSecretsErr(err error, forms []string) error {
	if err == nil || !hasSecret(err.Error(), forms) {
		return err
	}
	return &secretHidden{msg: hideSecrets(err.Error(), forms), err: err}
}

// hideSecretsJSON takes the forms out of every text value of a JSON value and leaves the rest of it, names
// included, as it was. Text that is not JSON is treated as plain text.
func hideSecretsJSON(raw json.RawMessage, forms []string) json.RawMessage {
	if len(raw) == 0 || len(forms) == 0 {
		return raw
	}
	// Without a backslash the text of every string is in raw as it is, so a search of raw settles it. With one, a
	// server may have written the key in another way ("\/" for "/", "\u002b" for "+"): then it is decoded first.
	found := bytes.IndexByte(raw, '\\') >= 0
	for _, f := range forms {
		if found || bytes.Contains(raw, []byte(f)) {
			found = true
			break
		}
	}
	if !found {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(hideSecrets(string(raw), forms))
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			return hideSecrets(t, forms)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k, val := range t { // names stay as they are: a schema's property or a tool's argument must still match
				t[k] = walk(val)
			}
		}
		return x
	}
	out, err := json.Marshal(walk(v))
	if err != nil {
		return json.RawMessage(`"` + hiddenMark + `"`)
	}
	return out
}

// secretValues collects the stored secrets of a saved JSON file: every text under a name ending in _enc, and the
// addresses of exportedNever.
func secretValues(b []byte) map[string]bool {
	out := map[string]bool{}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return out
	}
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for k, val := range t {
				if s, ok := val.(string); ok && s != "" && (strings.HasSuffix(k, "_enc") || exportedNever[k]) {
					out[s] = true
				}
				walk(val)
			}
		}
	}
	walk(v)
	return out
}

// secretDropped reports whether a save removed or replaced a secret that the save before it held. The second copy
// of the file (.bak) is the save before, so it would keep the removed key readable until some later save: the
// caller brings it up to date at once with refreshCopy.
func secretDropped(before, after []byte) bool {
	if len(before) == 0 {
		return false
	}
	now := secretValues(after)
	for s := range secretValues(before) {
		if !now[s] {
			return true
		}
	}
	return false
}

// secretEnvName reports whether an environment variable, by its name, holds a login: a token, a key, a password,
// or the way to somebody's SSH agent.
func secretEnvName(name string) bool {
	n := strings.ToUpper(name)
	if n == "TOKENIZERS_PARALLELISM" { // a switch of the Hugging Face tokenizers, no token
		return false
	}
	if n == "SSH_AUTH_SOCK" || n == "KEY" || strings.HasSuffix(n, "_KEY") || strings.HasSuffix(n, "_KEYS") || strings.HasSuffix(n, "_AUTH") {
		return true
	}
	for _, w := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "PASSPHRASE", "CREDENTIAL", "APIKEY", "API_KEY", "ACCESS_KEY", "PRIVATE_KEY", "SIGNING_KEY", "COOKIE"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// envKeep adds back the variables of from whose names begin with one of the prefixes: the few logins a program is
// meant to have, such as uv's login for a private package index (UV_INDEX_NAME_PASSWORD).
func envKeep(env, from []string, prefixes ...string) []string {
	for _, kv := range from {
		name, _, _ := strings.Cut(kv, "=")
		for _, p := range prefixes {
			if strings.HasPrefix(strings.ToUpper(name), p) && secretEnvName(name) {
				env = append(env, kv)
				break
			}
		}
	}
	return env
}

// uvBaseEnv is the environment uv starts from: no logins but its own for a private package index.
func uvBaseEnv() []string {
	env := os.Environ()
	return envKeep(envNoSecrets(env), env, "UV_INDEX_")
}

// envNoSecrets is env without the variables that hold a login by their name. Programs that Outpost downloads and runs (llama.cpp, vLLM, uv, a
// browser), the built-in node and commands on a node without a sandbox get this instead of everything the
// machine's owner has in the service's or the shell's environment. A value Outpost itself hands over (the model
// server's own key) is added by the caller afterwards. It is a list of names to leave out, not of names to pass:
// graphics drivers and Python read many variables nobody can list, and a model that no longer finds its GPU is
// the worse fault.
func envNoSecrets(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if secretEnvName(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
