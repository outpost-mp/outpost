package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The tray opens the join page with a one-time code, never the control token (P2-20).
func TestJoinPageUsesOneTimeLink(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	n.llama = newLlamaMgr(n)
	n.rpc = newRPCMgr(n)
	mux := n.controlMux("secret-token")
	do := func(method, path string, hdr map[string]string, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	// the token in an address no longer works anywhere
	if w := do("GET", "/status?t=secret-token", nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("token in address accepted: %d", w.Code)
	}
	if w := do("GET", "/status", map[string]string{"X-Outpost-Token": "secret-token"}, ""); w.Code != 200 {
		t.Errorf("header token refused: %d", w.Code)
	}
	if w := do("GET", "/join?c=nope", nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("join page without a code: %d", w.Code)
	}
	if w := do("POST", "/join-link", nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("join-link without the token: %d", w.Code)
	}
	w := do("POST", "/join-link", map[string]string{"X-Outpost-Token": "secret-token"}, "")
	code := strings.Trim(strings.SplitN(strings.SplitN(w.Body.String(), `"code":"`, 2)[1], `"`, 2)[0], " ")
	if w.Code != 200 || code == "" {
		t.Fatalf("join-link: %d %s", w.Code, w.Body.String())
	}
	page := do("GET", "/join?c="+code, nil, "")
	if page.Code != 200 || strings.Contains(page.Body.String(), "secret-token") || !strings.Contains(page.Body.String(), "X-Outpost-Page") {
		t.Fatalf("join page: %d (must not contain the control token)", page.Code)
	}
	if w := do("GET", "/join?c="+code, nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("link code worked twice: %d", w.Code)
	}
	// the page key opens the join call and nothing else
	key := strings.SplitN(strings.SplitN(page.Body.String(), "'X-Outpost-Page': '", 2)[1], "'", 2)[0]
	if w := do("POST", "/pause", map[string]string{"X-Outpost-Page": key}, ""); w.Code != http.StatusForbidden {
		t.Errorf("page key reached /pause: %d", w.Code)
	}
	if w := do("POST", "/join", map[string]string{"X-Outpost-Page": "wrong"}, `{"token":"x"}`); w.Code != http.StatusForbidden {
		t.Errorf("wrong page key: %d", w.Code)
	}
	if w := do("POST", "/join", map[string]string{"X-Outpost-Page": key}, `{}`); w.Code == http.StatusForbidden {
		t.Errorf("page key refused for join: %d", w.Code)
	}
}
