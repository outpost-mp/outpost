package main

// What an error message says to the person. A message names what went wrong and what to do about it. Most messages
// are written that way where they are raised; this file covers what those places cannot: causes that come from the
// operating system, the network or another server ("connection refused", "HTTP 502"), and the short answers that many
// routes share ("no such task"). The rules are in docs/DESIGN.md section 8; error_text_test.go checks them.

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
)

// sysAdvice maps the text of a system or network error to one sentence on what to do. The first match wins, so the
// more specific ones come first. Code elsewhere sorts errors by words in their text ("timed out", "certificate",
// "401"), so an advice must not hold any of the words in explainReserved.
var sysAdvice = []struct {
	any    []string // lower case
	advice string
}{
	{[]string{"no space left on device", "not enough space on the disk", "disk quota exceeded"},
		"The disk is full there: free some space, then try again."},
	{[]string{"read-only file system"},
		"The disk there cannot be written: check how it is mounted and that it is healthy."},
	{[]string{"too many open files"},
		"That machine has run out of file handles: restart Outpost there, and raise its open-files limit if it comes back."},
	{[]string{": permission denied", ": operation not permitted", ": access is denied"},
		"Outpost's account is not allowed to use that: check the owner and permissions."},
	{[]string{"no such host", "temporary failure in name resolution", "server misbehaving"},
		"The name could not be looked up: check the spelling, and that the machine has a working DNS server and connection."},
	{[]string{"connection refused", "actively refused it"},
		"Nothing answers on that address and port: check that the program there is running and the port is right."},
	{[]string{"no route to host", "network is unreachable", "unreachable network", "unreachable host"},
		"That address cannot be reached from here: check the network connection, the address and any firewall."},
	{[]string{"certificate has expired or is not yet valid"},
		"Check the clock on both machines first; if they are right, the other side must renew it."},
	{[]string{"certificate signed by unknown authority", "certificate is not trusted"},
		"This machine does not know who issued it: check that the address is the right one, and whether a proxy sits in between."},
	{[]string{"i/o timeout", "context deadline exceeded", "client.timeout exceeded", "tls handshake timeout", "connection timed out", "did not properly respond after a period of time"},
		"There was no answer in time: check that the other side is on and reachable, then try again."},
	{[]string{"connection reset by peer", "forcibly closed by the remote host", "write: broken pipe"},
		"The connection dropped partway: try again."},
}

// explainReserved are words that code here and in the web UI looks for in an error's text to decide what to do.
var explainReserved = []string{"timed out", "timeout", "401", "403", "certificate", "offline", "download:", "extract:", "too long", "at most",
	"password", "encrypt", "llama-server", "planner", "api key", "no such ", "no ready node", "already in the library", "inference lost", "gone"}

// outsideNames are the services on the internet that Outpost itself calls, by host name.
var outsideNames = map[string]string{
	"huggingface.co": "Hugging Face", "api.github.com": "GitHub", "github.com": "GitHub", "pypi.org": "PyPI",
	"go.dev": "go.dev", "nodejs.org": "nodejs.org", "api.anthropic.com": "The Claude API", "openrouter.ai": "OpenRouter",
	"googlechromelabs.github.io": "Chrome for Testing", "files.openscad.org": "openscad.org", "ntfy.sh": "ntfy.sh",
}

// outsideDown finds a request to one of them that got no answer, as Go words it: Get "https://host/path": cause.
var outsideDown = regexp.MustCompile(`(?:Get|Head|Post) "https://([a-z0-9.-]+)[^"\s]*": (` +
	`(?:proxyconnect tcp: )?dial tcp[^()";]*?(?:no such host|server misbehaving|name resolution|i/o timeout|connection refused|actively refused it|` +
	`no route to host|network is unreachable|unreachable network|unreachable host|connection timed out|failed to respond)(?: and means that[^.]*)?\.?` +
	`|context deadline exceeded|net/http: TLS handshake timeout)(?: \(Client\.Timeout[^)]*\))?`)

const outsideAdvice = "The internet connection of the machine that asked seems to be down. Try again when it is back; what is on your own machines keeps working."

// plainOutside rewrites such a request for a person: advice about a name's spelling or a program that should be running
// there would send them the wrong way when their internet is down.
func plainOutside(msg string) string {
	if !strings.Contains(msg, ` "https://`) {
		return msg
	}
	hit := false
	out := outsideDown.ReplaceAllStringFunc(msg, func(s string) string {
		m := outsideDown.FindStringSubmatch(s)
		name := outsideNames[m[1]]
		if name == "" {
			return s
		}
		hit = true
		why := "there was no answer"
		switch l := strings.ToLower(m[2]); {
		case strings.Contains(l, "lookup "):
			why = "its name could not be looked up"
		case strings.Contains(l, "refused"):
			why = "the connection was turned down"
		case strings.Contains(l, "unreachable"), strings.Contains(l, "no route"):
			why = "there is no route to it"
		}
		return "\x00" + name + " could not be reached (" + why + ")"
	})
	if !hit {
		return msg
	}
	for _, name := range outsideNames { // "Hugging Face: Hugging Face could not be reached"
		out = strings.ReplaceAll(out, name+": \x00"+name, name)
	}
	out = strings.ReplaceAll(out, "\x00", "")
	if strings.Contains(out, outsideAdvice) {
		return out
	}
	return sentence(out) + " " + outsideAdvice
}

// sysAdviceFor is the advice for a system cause named in msg, or "".
func sysAdviceFor(msg string) string {
	l := strings.ToLower(msg)
	for _, a := range sysAdvice {
		for _, s := range a.any {
			if strings.Contains(l, s) {
				return a.advice
			}
		}
	}
	return ""
}

// advised is msg with the advice for a system cause it names at the end. A message without one, or that already has
// it, comes back as it is.
func advised(msg string) string {
	msg = plainOutside(msg)
	adv := sysAdviceFor(msg)
	if adv == "" || strings.Contains(msg, adv) {
		return msg
	}
	msg = strings.TrimRight(msg, " \n")
	if !strings.HasSuffix(msg, ".") && !strings.HasSuffix(msg, "!") && !strings.HasSuffix(msg, "?") {
		msg += "."
	}
	return msg + " " + adv
}

// explainErr is an error's text for a log line or a person, with advice. It is safe with a nil error.
func explainErr(err error) string {
	if err == nil {
		return "no reason given"
	}
	return advised(err.Error())
}

// httpSays names an HTTP status another server answered with, and what it means for the person.
func httpSays(code int) string {
	s := ""
	switch {
	case code == 400 || code == 422:
		s = "it did not accept the request"
	case code == 401:
		s = "it wants a sign-in, or refused the one it was given"
	case code == 402:
		s = "it wants payment: check the account's credit"
	case code == 403:
		s = "it refused access"
	case code == 404 || code == 410:
		s = "nothing is at that address: check it"
	case code == 408 || code == 504:
		s = "it did not answer in time: try again"
	case code == 413:
		s = "it says this is too large"
	case code == 429:
		s = "too many requests: wait a few minutes, then try again"
	case code >= 500:
		s = "that server has a problem: try again later"
	case code >= 300 && code < 400:
		s = "it points to another address: use that one"
	default:
		s = strings.ToLower(http.StatusText(code))
	}
	if s == "" {
		return fmt.Sprintf("HTTP %d", code)
	}
	return fmt.Sprintf("HTTP %d (%s)", code, s)
}

// Answers that many routes share. They are read in the web UI, in the command line client and by API callers, so they
// do not assume a page.
const (
	msgBadRequest  = "Outpost could not read this request. In the web UI, reload the page and try again; in an API call, check the JSON and the field types"
	msgNodeOffline = "node is offline: check that its machine is on, awake and connected, then try again"
	msgAdminOnly   = "only an admin can do this: ask one, or sign in with an admin account"
	msgNoPaid      = "you do not have permission to use paid cloud models; pick a planner on your nodes, or ask an admin"
	msgSignIn      = "login required: sign in again, or send a valid API token"
	msgMismatch    = "; the node and the controller may run different Outpost versions: update both, then try again"
)

// gone is the answer for an item that is not there, or that the caller may not see (the two must look the same).
func gone(kind string) string {
	switch kind {
	case "node":
		return "no such node: it may have been removed. The Nodes page and `outpost nodes` list the ones there are"
	case "model":
		return "no such model: it may have been removed. The Models page and `outpost models` list the ones there are"
	}
	return "no such " + kind + ": it may have been deleted, or the link or ID is wrong"
}

// explainBody is a JSON answer with advice added to its "error" text. The caller's map is left as it is.
func explainBody(v any) any {
	switch m := v.(type) {
	case map[string]string:
		if a := advised(m["error"]); a != m["error"] {
			m = maps.Clone(m)
			m["error"] = a
			return m
		}
	case map[string]any:
		if e, _ := m["error"].(string); advised(e) != e {
			m = maps.Clone(m)
			m["error"] = advised(e)
			return m
		}
	}
	return v
}
