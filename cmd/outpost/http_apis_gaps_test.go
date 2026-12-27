package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// Tests for web APIs that mutation testing (testing/mutate) showed were missing: saved APIs and their tokens are
// not lost, a request goes only where the person said yes, and a reply is never shown as whole when it is not.

func TestAPIsSurviveARestart(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	restart := func() { c.apis = apiStore{} }
	for name, there := range map[string]func() bool{
		"by id":              func() bool { return c.apiByID(id) != nil },
		"by name":            func() bool { a := c.apiByName(" GITEA "); return a != nil && a.CertPin != "" && a.TokenEnc != "" },
		"its id as the name": func() bool { return c.apiByName(id) != nil },
		"for chats":          func() bool { return len(c.apiChatList()) == 1 },
		"a change":           func() bool { a, err := c.apiUpdate(id, func(*HTTPAPI) {}); return err == nil && a != nil },
		"the list": func() bool {
			rec := httptest.NewRecorder()
			c.handleListAPIs(rec, nil)
			return strings.Contains(rec.Body.String(), `"gitea"`)
		},
	} {
		restart()
		if !there() {
			t.Errorf("first asked for after a restart, %s: the API is gone", name)
		}
	}
	restart()
	if code, v := do("POST", "/api/http-apis", `{"name":"two","kind":"other","url":"http://127.0.0.1:1","token":"k-123456"}`); code != 200 {
		t.Fatalf("add: %d %v", code, v)
	}
	restart()
	if c.apiByName("gitea") == nil || c.apiByName("two") == nil {
		t.Fatal("adding an API after a restart lost one")
	}
	restart()
	if code, _ := do("DELETE", "/api/http-apis/"+id, ""); code != 200 {
		t.Errorf("delete: %d", code)
	}
	restart()
	if c.apiByName("gitea") != nil || c.apiByName("two") == nil {
		t.Error("after a delete and a restart")
	}
}

func TestAPIsDamagedFileIsKept(t *testing.T) {
	c, _, do := apiFixture(t)
	bad := `[{"id":"a1","name":"gitea","token_enc":"precious"`
	if err := os.WriteFile(c.apisPath(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := do("POST", "/api/http-apis", `{"name":"two","kind":"other","url":"http://127.0.0.1:1","token":"k-123456"}`); code != 200 {
		t.Fatal("cannot add an API")
	}
	if b, _ := os.ReadFile(c.apisPath() + ".bad"); string(b) != bad {
		t.Errorf("the damaged file was not kept: %q", b)
	}
	if n := len(c.apis.items); n != 1 {
		t.Errorf("%d APIs", n)
	}
}

func TestAPISaveFailureIsReported(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	_, _ = c.apiUpdate(id, func(a *HTTPAPI) { a.Pending = strings.Repeat("ab", 32) })
	if err := os.Remove(c.apisPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.apisPath()+"/x", 0o700); err != nil { // a folder in its place: no write can succeed
		t.Fatal(err)
	}
	for _, r := range [][3]string{
		{"POST", "/api/http-apis", `{"name":"two","kind":"other","url":"http://127.0.0.1:1","token":"k-123456"}`},
		{"POST", "/api/http-apis/" + id, `{"chat":false}`},
		{"POST", "/api/http-apis/" + id + "/trust", `{"fingerprint":"` + strings.Repeat("AB ", 32) + `"}`},
		{"DELETE", "/api/http-apis/" + id, ``},
	} {
		if code, v := do(r[0], r[1], r[2]); code != 500 || v["error"] == nil {
			t.Errorf("%s %s: %d %v", r[0], r[1], code, v)
		}
	}
}

func TestAPIAddAndEditRefusals(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	add := func(name, kind, url, token string) (int, string) {
		b, _ := json.Marshal(map[string]string{"name": name, "kind": kind, "url": url, "token": token})
		code, v := do("POST", "/api/http-apis", string(b))
		return code, fmt.Sprint(v["error"])
	}
	const ok = "http://127.0.0.1:1"
	for _, tc := range [][5]string{
		{"x", "gitlab", ok, "k-123456", "kind of API"},
		{"two words", "other", ok, "k-123456", "one word"},
		{"", "other", ok, "k-123456", "one word"},
		{strings.Repeat("n", 41), "other", ok, "k-123456", "one word"},
		{"x", "other", "ftp://192.0.2.1", "k-123456", "https://"},
		{"x", "other", "", "k-123456", "give the address"},
		{"x", "other", ok, " ", "give the token"},
		{"x", "other", ok, strings.Repeat("k", apiMaxToken+1), "give the token"},
		{" GITEA ", "other", ok, "k-123456", "already an API with that name"},
	} {
		if code, msg := add(tc[0], tc[1], tc[2], tc[3]); code != 400 || !strings.Contains(msg, tc[4]) {
			t.Errorf("%.60v: %d %s", tc, code, msg)
		}
	}
	if code, v := do("POST", "/api/http-apis/"+id, `{"token":"a\nb"}`); code != 400 {
		t.Errorf("a token with a line break: %d %v", code, v)
	}
	for _, r := range [][2]string{{"POST", "/api/http-apis/nope"}, {"POST", "/api/http-apis/nope/check"}, {"POST", "/api/http-apis/nope/trust"}, {"POST", "/api/http-apis/nope/test"}, {"DELETE", "/api/http-apis/nope"}} {
		if code, _ := do(r[0], r[1], `{}`); code != 404 {
			t.Errorf("%v: %d", r, code)
		}
	}
	for _, p := range []string{"", "/" + id, "/" + id + "/trust"} {
		if code, _ := do("POST", "/api/http-apis"+p, `{"name":`); code != 400 {
			t.Errorf("broken JSON to %q: %d", p, code)
		}
	}
	if len(c.apis.items) != 1 {
		t.Fatalf("%d APIs after refusals", len(c.apis.items))
	}
	// No certificate waits, so there is nothing to trust, whatever fingerprint is sent.
	for _, fp := range []string{"", srv.fingerprint()} {
		if code, _ := do("POST", "/api/http-apis/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, fp)); code != 409 {
			t.Errorf("trust %q with nothing waiting: %d", fp, code)
		}
	}
	for i := 1; i < maxHTTPAPIs; i++ {
		c.apis.items = append(c.apis.items, &HTTPAPI{ID: fmt.Sprint("x", i), Name: fmt.Sprint("x", i)})
	}
	if code, msg := add("last", "other", ok, "k-123456"); code != 400 || !strings.Contains(msg, "at most") {
		t.Errorf("one API too many: %d %s", code, msg)
	}
	c.apis.items = c.apis.items[:maxHTTPAPIs-1]
	if code, msg := add("last", "other", ok, "k-123456"); code != 200 {
		t.Errorf("the last API: %d %s", code, msg)
	}
}

// A new token is used from the next request on, the old one is not, and the test's date starts over.
func TestAPINewToken(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	do("POST", "/api/http-apis/"+id+"/test", "")
	if c.apiByID(id).Tested.IsZero() {
		t.Fatal("no test date")
	}
	do("POST", "/api/http-apis/"+id, `{"chat":true}`)
	if c.apiByID(id).Tested.IsZero() {
		t.Error("another setting took the test date away")
	}
	const fresh = "fresh-t0ken-uvwxyz"
	if code, v := do("POST", "/api/http-apis/"+id, `{"token":" `+fresh+` "}`); code != 200 || v["tested"] != nil {
		t.Errorf("new token: %d %v", code, v)
	}
	res, err := c.apiDo(context.Background(), c.apiByID(id), &apiRequest{Path: "/echo"})
	if err != nil || strings.Contains(res.Text, fresh) {
		t.Fatalf("%v %+v", err, res)
	}
	seen := srv.requests()
	if got := seen[len(seen)-1].Auth; got != "token "+fresh {
		t.Errorf("sent %q", got)
	}
	raw, _ := os.ReadFile(c.apisPath())
	if strings.Contains(string(raw), fresh) {
		t.Error("the new token is stored in plain text")
	}
	log, _ := os.ReadFile(c.dataDir + "/audit.log")
	if !strings.Contains(string(log), "gitea (new token)") || strings.Contains(string(log), fresh) {
		t.Errorf("audit log: %s", log)
	}
}

// What the Test button says, for each way it can end.
func TestAPITestButton(t *testing.T) {
	c, _, do := apiFixture(t)
	var mu sync.Mutex
	status, last := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		last = r.Method + " " + r.URL.Path + " " + r.Header.Get("Accept") + " " + r.Header.Get("X-GitHub-Api-Version") + " " + r.Header.Get("User-Agent")
		w.WriteHeader(status)
	}))
	defer srv.Close()
	for kind, want := range map[string]string{
		apiKindGitea: "GET /api/v1/user   Outpost", apiKindGitHub: "GET /api/v3/user application/vnd.github+json 2022-11-28 Outpost",
		apiKindProxmox: "GET /api2/json/version   Outpost", apiKindOther: "GET /   Outpost",
	} {
		code, v := do("POST", "/api/http-apis", fmt.Sprintf(`{"name":%q,"kind":%q,"url":%q,"token":"root@pam!x=12345678"}`, kind, kind, srv.URL))
		if code != 200 {
			t.Fatalf("%s: %d %v", kind, code, v)
		}
		id := v["id"].(string)
		for st, msg := range map[int]string{200: "", 204: "", 401: "refused the token", 403: "refused the token", 404: "is the address right", 302: "is the address right", 500: "HTTP 500"} {
			if kind == apiKindOther && st == 404 { // nothing at the bare address says nothing about the token
				msg = "could not be tried"
			}
			mu.Lock()
			status = st
			mu.Unlock()
			_, _ = c.apiUpdate(id, func(a *HTTPAPI) { a.Tested = time.Time{} })
			_, v := do("POST", "/api/http-apis/"+id+"/test", "")
			got, _ := v["error"].(string)
			if (msg == "") != (got == "") || !strings.Contains(got, msg) || (v["tested"] != nil) != (msg == "") {
				t.Errorf("%s, HTTP %d: %v", kind, st, v)
			}
		}
		if last != want {
			t.Errorf("%s asked for %q, want %q", kind, last, want)
		}
	}
}

// apiReplies is an API whose reply the test chooses.
func apiReplies(t *testing.T, c *Controller, h http.HandlerFunc) *HTTPAPI {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	enc, err := c.encrypt("Bearer k-123456")
	if err != nil {
		t.Fatal(err)
	}
	return &HTTPAPI{ID: "api_r", Name: "r", Kind: apiKindOther, BaseURL: srv.URL, HeaderName: "Authorization", HeaderEnc: enc, TokenEnc: enc}
}

// Go drops only an Authorization header when a redirect leaves the host. A key in a header of another name must stay
// at the saved address too, and is not sent again after a detour.
func TestAPIKeyHeaderStaysAtTheAddress(t *testing.T) {
	c, _, _ := apiFixture(t)
	var mu sync.Mutex
	seen := map[string]string{}
	note := func(what string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen[what] = r.Header.Get("X-Api-Key")
	}
	var home string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note("other", r)
		if r.URL.Path == "/back" {
			http.Redirect(w, r, home+"/api/end", http.StatusFound)
		}
	}))
	defer other.Close()
	a := apiReplies(t, c, func(w http.ResponseWriter, r *http.Request) {
		note(r.URL.Path, r)
		switch r.URL.Path {
		case "/api/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		case "/api/detour":
			http.Redirect(w, r, other.URL+"/back", http.StatusFound)
		case "/api/outside":
			http.Redirect(w, r, "/apis", http.StatusFound)
		case "/api/inside":
			http.Redirect(w, r, "/api/end", http.StatusFound)
		}
	})
	home = a.BaseURL
	a.BaseURL += "/api"
	a.HeaderName = "X-Api-Key"
	const key = "Bearer k-123456"
	for path, want := range map[string]map[string]string{
		"/away":    {"/api/away": key, "other": ""},
		"/detour":  {"/api/detour": key, "other": "", "/api/end": ""},
		"/outside": {"/api/outside": key, "/apis": ""},
		"/inside":  {"/api/inside": key, "/api/end": key},
	} {
		seen = map[string]string{}
		if _, err := c.apiDo(context.Background(), a, &apiRequest{Path: path}); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		mu.Lock()
		if !reflect.DeepEqual(seen, want) {
			t.Errorf("%s: %v, want %v", path, seen, want)
		}
		mu.Unlock()
	}
}

// A reply that broke off is said to be incomplete: half a log must not be read as "no errors".
func TestAPIReplyCutShort(t *testing.T) {
	c, _, _ := apiFixture(t)
	first := "step 1 ok\n"
	a := apiReplies(t, c, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	res, err := c.apiDo(context.Background(), a, &apiRequest{Path: "/log"})
	if err != nil || !res.CutShort || res.Text != first {
		t.Fatalf("%+v %v", res, err)
	}
	if out := apiResultText("r", "GET", "/log", res, 0, 0); !strings.Contains(out, "only its beginning") || !strings.HasSuffix(out, first) {
		t.Errorf("%q", out)
	}
	first = "größe 5 \xe2\x82" // broken off inside a character: still text
	if res, err := c.apiDo(context.Background(), a, &apiRequest{Path: "/log"}); err != nil || res.Binary || res.Text != "größe 5 " {
		t.Errorf("%+v %v", res, err)
	}
	first = ""
	var nr *apiNoReply
	if _, err := c.apiDo(context.Background(), a, &apiRequest{Path: "/log"}); !errors.As(err, &nr) || !strings.Contains(err.Error(), "HTTP 200") {
		t.Errorf("nothing of the reply arrived: %v", err)
	}
}

func TestAPIReplyTooLong(t *testing.T) {
	c, _, _ := apiFixture(t)
	n := apiMaxReply
	a := apiReplies(t, c, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, strings.Repeat("a", n-1)+"é")
	})
	res, err := c.apiDo(context.Background(), a, &apiRequest{Path: "/"})
	if err != nil || !res.Truncated || res.CutShort || res.Binary || res.Bytes != apiMaxReply || res.Text != strings.Repeat("a", n-1) || !utf8.ValidString(res.Text) {
		t.Fatalf("cut in a character: %v, %d characters, %+v", err, len(res.Text), res.Truncated)
	}
	if out := apiResultText("r", "GET", "/", res, 0, 0); !strings.Contains(out, "Only the first 4 MB") {
		t.Errorf("%.300q", out)
	}
	n--
	res, err = c.apiDo(context.Background(), a, &apiRequest{Path: "/"})
	if err != nil || res.Truncated || !strings.HasSuffix(res.Text, "é") {
		t.Errorf("exactly the limit: %v %v", err, res.Truncated)
	}
}

func TestAPIDecodeContentKeepsTheRest(t *testing.T) {
	enc := base64.StdEncoding.EncodeToString([]byte("on: push\n"))
	const id = "90071992547409931234"
	out := apiDecodeContent("application/json; charset=utf-8", []byte(`[{"id":`+id+`,"url":"a?b&c","file":{"encoding":"base64","content":"`+enc[:4]+`\n`+enc[4:]+`"}}]`))
	if !strings.Contains(out, id) || !strings.Contains(out, `"on: push\n"`) || !strings.Contains(out, "a?b&c") || !strings.Contains(out, "decoded from base64") {
		t.Errorf("%s", out)
	}
	bin := base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe, 0})
	for _, same := range []string{
		`{"encoding":"base64","content":"` + enc + `"}` + "\n" + `{"next":"line"}`, // one object per line: the second must not vanish
		`{"encoding":"base64","content":"` + bin + `"}`,
		`{"encoding":"base64","content":"` + base64.StdEncoding.EncodeToString([]byte("a\x00b")) + `"}`,
		`{"encoding":"base64","content":"not base64!"}`,
		`{"encoding":"none","note":"base64","content":"` + enc + `"}`,
		`{"encoding":"base64","content":`,
	} {
		if got := apiDecodeContent("application/json", []byte(same)); got != same {
			t.Errorf("%s became %s", same, got)
		}
	}
	text := `{"encoding":"base64","content":"` + enc + `"}`
	if got := apiDecodeContent("text/plain", []byte(text)); got != text {
		t.Errorf("not JSON, but changed: %s", got)
	}
}

func TestAPIResultTextParts(t *testing.T) {
	at := func(res apiResult, start, tail int) string {
		res.Status, res.StatusText = 200, "OK"
		return apiResultText("g", "GET", "/p", &res, start, tail)
	}
	for _, text := range []string{"", " \n"} {
		if out := at(apiResult{Text: text}, 0, 0); !strings.Contains(out, "no body") {
			t.Errorf("%q: %q", text, out)
		}
	}
	if out := at(apiResult{Text: "a\nb\nc\n"}, 0, 3); strings.Contains(out, "Showing") || !strings.HasSuffix(out, "a\nb\nc\n") {
		t.Errorf("a tail as long as the text: %q", out)
	}
	if out := at(apiResult{Text: "a\nb\nc\n"}, 0, 2); !strings.HasSuffix(out, "last 2 of 3 lines.\nb\nc") {
		t.Errorf("tail: %q", out)
	}
	full := strings.Repeat("é", apiReplyShown)
	if out := at(apiResult{Text: full}, 0, 0); strings.Contains(out, "Showing") || !strings.HasSuffix(out, full) {
		t.Error("a text that just fits is paged")
	}
	if out := at(apiResult{Text: full + "end"}, apiReplyShown, 0); !strings.HasSuffix(out, "\nend") || strings.Contains(out, "Call again") {
		t.Errorf("last page: %q", out)
	}
	for _, start := range []int{-1, apiReplyShown + 4} {
		if out := at(apiResult{Text: full + "end"}, start, 0); !strings.Contains(out, "characters 0-") {
			t.Errorf("start %d: %.300q", start, out)
		}
	}
}

// Every form of a saved secret is taken out of a reply, alone or inside other text.
func TestAPIScrubEveryKind(t *testing.T) {
	c, _, _ := apiFixture(t)
	basic := base64.StdEncoding.EncodeToString([]byte("admin:hunter22"))
	for _, tc := range []struct {
		kind, token string
		secrets     []string
	}{
		{apiKindGitea, "gt-123456", []string{"gt-123456"}},
		{apiKindGitHub, "ghp-123456", []string{"ghp-123456", "Bearer ghp-123456"}},
		{apiKindProxmox, "root@pam!x=12345678-9", []string{"12345678-9", "root@pam!x=12345678-9"}},
		{apiKindOther, "Bearer other-1234", []string{"other-1234"}},
		{apiKindOther, "Basic " + basic, []string{basic, "admin:hunter22", "hunter22"}},
	} {
		_, hv, err := apiHeaderFor(tc.kind, "", tc.token)
		if err != nil {
			t.Fatal(err)
		}
		h, _ := c.encrypt(hv)
		tok, _ := c.encrypt(tc.token)
		header, scrub, err := c.apiSecrets(&HTTPAPI{HeaderEnc: h, TokenEnc: tok})
		if err != nil || header != hv {
			t.Fatalf("%s: %q %v", tc.kind, header, err)
		}
		for _, s := range tc.secrets {
			if out := apiScrub("<"+s+">", scrub); strings.Contains(out, s) || !strings.HasPrefix(out, "<") || !strings.HasSuffix(out, ">") {
				t.Errorf("%s: %q stays as %q", tc.kind, s, out)
			}
		}
	}
	if _, _, err := c.apiSecrets(&HTTPAPI{HeaderEnc: "AAAA"}); err == nil {
		t.Error("a token of another controller was read")
	}
}

func TestAPIPrepareBodies(t *testing.T) {
	send, shown, err := apiPrepare(&apiRequest{Method: " post ", Path: "/x", Body: `{"id":90071992547409931234,"t":"a<b"}`})
	if err != nil || string(send) != `{"id":90071992547409931234,"t":"a<b"}` || !strings.Contains(shown, "90071992547409931234") {
		t.Errorf("a body given as text: %s %s %v", send, shown, err)
	}
	for _, tc := range []struct {
		ar   apiRequest
		want string
	}{
		{apiRequest{Method: "POST", Path: "/x", Body: "{broken"}, "must be JSON"},
		{apiRequest{Method: "HEAD", Path: "/x", Body: map[string]any{"a": 1}}, "has no body"},
		{apiRequest{Method: "POST", Path: "/x", Base64: []string{"a"}}, "there is no body"},
		{apiRequest{Method: "POST", Path: "/x", Body: []any{"a"}, Base64: []string{"a"}}, "JSON object"},
		{apiRequest{Method: "POST", Path: "/x", Body: map[string]any{"a": 1}, Base64: []string{"a"}}, `no text field "a"`},
		{apiRequest{Method: "POST", Path: "/x", Body: map[string]any{"a": strings.Repeat("x", apiMaxBody)}}, "larger than 32 KB"},
		{apiRequest{Method: "POST", Path: "/x", Body: map[string]any{"k\u200b": 1}}, "invisible"},
		{apiRequest{Method: "POST", Path: "/x", Body: []any{map[string]any{"k": []any{"\u2028"}}}}, "invisible"},
		{apiRequest{Path: "/x", Accept: "a\nb"}, "media type"},
		{apiRequest{Path: "/x", Accept: strings.Repeat("a", 201)}, "media type"},
		{apiRequest{Path: "/" + strings.Repeat("a", apiMaxPath)}, "longer than"},
		{apiRequest{Path: "/%zz"}, "%-escape"},
		{apiRequest{Path: "/a%5cb"}, `\`},
		{apiRequest{Path: ""}, "start with /"},
	} {
		if _, _, err := apiPrepare(&tc.ar); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%.80v: %v, want %q", tc.ar, err, tc.want)
		}
	}
	for _, p := range []string{"/" + strings.Repeat("é", apiMaxPath-1), "/a?next=/../b", "/a..b/...", "/a%20b"} {
		if err := apiCheckPath(p); err != nil {
			t.Errorf("%.40s: %v", p, err)
		}
	}
	// The caller's body is what the card showed; encoding a field must not change it.
	body := map[string]any{"content": "text", "path": "p"}
	if _, _, err := apiPrepare(&apiRequest{Method: "POST", Path: "/x", Body: body, Base64: []string{"content"}}); err != nil || body["content"] != "text" {
		t.Errorf("%v %v", body, err)
	}
}

// The yes on the card is for the API as it was shown. One that changed while the card was open gets nothing.
func TestAPIChangedWhileTheCardIsOpen(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	saved := *c.apiByID(id)
	ch := c.chats["chat_a"]
	ct := c.newClusterTools(ch.ID, true, "")
	ct.ssh = true
	n := len(srv.requests())
	for name, change := range map[string]func(*HTTPAPI){
		"switched off":        func(a *HTTPAPI) { a.NoChat = true },
		"another certificate": func(a *HTTPAPI) { a.CertPin = strings.Repeat("ab", 32) },
		"waits for trust":     func(a *HTTPAPI) { a.Pending = strings.Repeat("ab", 32) },
		"another address":     func(a *HTTPAPI) { a.BaseURL += "/x" },
		"another token":       func(a *HTTPAPI) { a.HeaderEnc = "AAAA" },
		"removed":             func(a *HTTPAPI) { a.ID = "gone" },
	} {
		c.apis.mu.Lock()
		*c.apis.items[0] = saved
		c.apis.mu.Unlock()
		done := make(chan string, 1)
		go func() {
			out, _ := ct.apiRequestTool(context.Background(), map[string]any{"api": "gitea", "method": "DELETE", "path": "/repos/a/b"})
			done <- out
		}()
		for i := 0; ; i++ { // the card is up: change the API, then say yes
			ch.mu.Lock()
			up := ch.Prompt != nil && ch.Prompt.State == "action"
			ch.mu.Unlock()
			if up {
				break
			}
			if i > 500 {
				t.Fatal("no card")
			}
			time.Sleep(10 * time.Millisecond)
		}
		c.apis.mu.Lock()
		change(c.apis.items[0])
		c.apis.mu.Unlock()
		<-apiWatchCard(c, ch, "yes")
		if out := <-done; !strings.Contains(out, "changed or removed") {
			t.Errorf("%s: %q", name, out)
		}
	}
	if got := srv.requests()[n:]; len(got) != 0 {
		t.Errorf("sent anyway: %v", got)
	}
}

func TestAPIAuditTextIsShortAndTellsBodiesApart(t *testing.T) {
	name, outcome := strings.Repeat("n", 40), "HTTP 200, chat, you allowed it"
	for _, ch := range []string{"p", "é"} {
		long := "/" + strings.Repeat(ch, 400)
		a, b := apiAuditText(name, "DELETE", long+"1", outcome, "one"), apiAuditText(name, "DELETE", long+"2", outcome, "one")
		if a == b || len(a) > auditDetailMax || !strings.Contains(a, "path 402 chars") || !strings.Contains(a, outcome) || !strings.Contains(a, "body 3 chars, sha256 ") || strings.Contains(a, "one") {
			t.Errorf("%d bytes: %q\n%q", len(a), a, b)
		}
	}
	if got := apiAuditText("g", "GET", "/user", "HTTP 200", ""); got != "g GET /user (HTTP 200)" {
		t.Errorf("%q", got)
	}
}

// A refused certificate or a connection that never came about means that nothing was sent, and is told so.
func TestAPIAWriteThatNeverLeftIsNotMaybeSent(t *testing.T) {
	c, srv, do := apiFixture(t)
	a := *c.apiByID(apiAddTrusted(t, srv, do, "gitea"))
	a.CertPin = "" // the system's authorities decide, and do not know this certificate (as after it ran out)
	before := len(srv.requests())
	write := &apiRequest{Method: "POST", Path: "/repos", Body: map[string]any{"name": "x"}}
	_, err := c.apiDo(context.Background(), &a, write)
	var nr *apiNoReply
	if err == nil || errors.As(err, &nr) || len(srv.requests()) != before {
		t.Errorf("refused certificate: %v; the server saw %d requests", err, len(srv.requests())-before)
	}
	c.apis.dial = func(ctx context.Context, network, addr string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
	write.Timeout = 50 * time.Millisecond
	if _, err = c.apiDo(context.Background(), &a, write); err == nil || errors.As(err, &nr) {
		t.Errorf("no connection in time: %v", err)
	}
}

func TestAPIErrorsThatAreNotTheServers(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	m := http.NewServeMux()
	c.apiRoutes(m)
	for _, what := range []string{"check", "test"} { // the page was closed meanwhile
		ctx, leave := context.WithCancel(context.Background())
		leave()
		r := httptest.NewRequest("POST", "/api/http-apis/"+id+"/"+what, strings.NewReader("{}")).WithContext(ctx)
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "adm"})
		m.ServeHTTP(httptest.NewRecorder(), r)
		if e := c.apiByID(id).Error; e != "" {
			t.Errorf("%s: a working API now says %q", what, e)
		}
	}
	_, _ = c.apiUpdate(id, func(x *HTTPAPI) { x.Error = "the API refused the token (HTTP 401)" })
	if code, v := do("POST", "/api/http-apis/"+id, `{"token":"a-new-token-1234"}`); code != 200 || c.apiByID(id).Error != "" {
		t.Errorf("a new token keeps the old one's error: %d %v", code, v)
	}
	c.apis.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c.apis.mu.Lock()
		c.apis.items = nil
		c.apis.mu.Unlock()
		return nil, errors.New("refused")
	}
	if code, v := do("POST", "/api/http-apis/"+id+"/check", ""); code != 404 {
		t.Errorf("removed while its certificate was read: %d %v", code, v)
	}
}
