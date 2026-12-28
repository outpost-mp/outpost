package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// OpenClaw believes whoever names its owner, so what a browser says about itself must not get there.
func TestOpenclawIsToldWhoItIs(t *testing.T) {
	h, host := sealedFixture(t, openclawKind)
	host.page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == openclawKind.Ready {
			return
		}
		_ = json.NewEncoder(w).Encode(r.Header)
	})
	sealedReady(t, h, "u1")
	if n := h.st.Accounts["u1"].N; !host.runs("outpost-openclaw-1.service") || n != 1 || h.kind.UIDs+n == hermesKind.UIDs+n {
		t.Fatalf("its unit: %v", host.starts)
	}
	r := httptest.NewRequest("GET", "https://ctl.example.local:8447/x", nil)
	for k, v := range map[string]string{"Cookie": signedIn(h.c, "u1"), "X-Openclaw-Scopes": "operator.read", "X-Outpost-User": "somebody", "X-Outpost-Other": "1",
		"X-Forwarded-For": "127.0.0.1", "Forwarded": "for=127.0.0.1", "X-Real-Ip": "127.0.0.1", "Authorization": "Bearer x", "Origin": "https://ctl.example.local:8447", "Accept": "text/html"} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.serveWeb(w, r)
	var got http.Header
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(w.Code, w.Body)
	}
	for k, want := range map[string]string{"X-Outpost-User": "owner", "X-Forwarded-For": "192.0.2.1", "Origin": "https://openclaw.outpost.internal", "X-Forwarded-Host": "openclaw.outpost.internal",
		"X-Openclaw-Scopes": "", "X-Outpost-Other": "", "Forwarded": "", "X-Real-Ip": "", "Authorization": "", "Cookie": ""} {
		if v := strings.Join(got[k], "|"); v != want {
			t.Errorf("%s: %q, want %q", k, v, want)
		}
	}
	if h.c.sealedApp("hermes").st.Accounts["u1"] != nil {
		t.Error("Hermes got an account by it")
	}
}

func TestSealedAppsAreApart(t *testing.T) {
	ids, ports, uids, hosts := map[string]bool{}, map[int]bool{}, map[int]bool{}, map[string]bool{}
	for _, k := range sealedKinds {
		if ids[k.ID] || ports[k.Port] || uids[k.UIDs] || hosts[k.Host] {
			t.Errorf("%s shares something with another app", k.Name)
		}
		ids[k.ID], ports[k.Port], uids[k.UIDs], hosts[k.Host] = true, true, true, true
		if k.UIDs < sealedKinds[0].UIDs || k.UIDs+1_000_000 > 1<<31-1 {
			t.Errorf("%s: system accounts from %d", k.Name, k.UIDs)
		}
		l := k.launchFor(&sealedVersion{Env: []string{"PATH=/image"}}, "tok", "Asia/Tokyo")
		env := strings.Join(l.Env, "\n")
		if l.WebPort == 0 || l.Name != k.Name || !strings.Contains(env, "PATH=/image") || !strings.Contains(env, "\nTZ=Asia/Tokyo") || !strings.Contains(env, "HTTPS_PROXY=http://127.0.0.1:19002") || !strings.Contains(env, "HOME=/opt/data") {
			t.Errorf("%s: %+v", k.Name, l)
		}
	}
}

func TestSealedMergeKeepsWhatIsThePersons(t *testing.T) {
	f := filepath.Join(t.TempDir(), "c.json")
	m := &sealedMerge{File: f, Set: map[string]any{"gateway.auth": map[string]any{"mode": "p"}, "a.b.c": 1.0}, New: map[string]any{"browser.enabled": false}}
	read := func() (v map[string]any) {
		t.Helper()
		if err := m.apply(); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(f)
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := read(); !reflect.DeepEqual(v["browser"], map[string]any{"enabled": false}) {
		t.Fatalf("a new file: %v", v)
	}
	// The person's own settings stay, Outpost's come back, whatever was put in their way.
	if err := os.WriteFile(f, []byte(`{"gateway":{"auth":{"mode":"token","token":"x"},"other":1},"a":"text","browser":{"enabled":true},"channels":{"telegram":{"on":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"gateway": map[string]any{"auth": map[string]any{"mode": "p"}, "other": 1.0}, "a": map[string]any{"b": map[string]any{"c": 1.0}},
		"browser": map[string]any{"enabled": true}, "channels": map[string]any{"telegram": map[string]any{"on": true}}}
	if v := read(); !reflect.DeepEqual(v, want) {
		t.Fatalf("%v", v)
	}
	for _, bad := range []string{"{ // a comment\n}", "null", ""} {
		if err := os.WriteFile(f, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		v := read()
		kept, _ := os.ReadFile(f + ".unreadable")
		if v["browser"] == nil || v["gateway"] == nil || string(kept) != bad {
			t.Errorf("%q: %v, kept %q", bad, v, kept)
		}
	}
	// The app can put something else there. It must start all the same.
	for range 2 {
		if err := errors.Join(os.Remove(f), os.MkdirAll(filepath.Join(f, "x"), 0o700)); err != nil {
			t.Fatal(err)
		}
		if v := read(); v["browser"] == nil {
			t.Errorf("a folder in its place: %v", v)
		}
	}
}

func TestOpenclawSettingsLeadThroughOutpost(t *testing.T) {
	b, _ := json.Marshal(openclawLaunch(&sealedVersion{}, "").Merge)
	for _, want := range []string{`"baseUrl":"http://127.0.0.1:19001/v1"`, `"url":"http://127.0.0.1:19001/mcp"`, `"proxy.proxyUrl":"http://127.0.0.1:19002"`, `"mode":"trusted-proxy"`, `"contextWindow":64000`, `"agents.defaults.model.primary":"outpost/auto"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s", want, b)
		}
	}
	if strings.Contains(string(b), launchTokenVar) {
		t.Error("it asks for launch's token")
	}
}
