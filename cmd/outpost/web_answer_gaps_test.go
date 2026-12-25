package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// webNode is a chat's search and pages without a network: every search gives links, every page is text.
func webNode(t *testing.T, pages map[string]string) (*Controller, func(outs ...*InferenceOutput) (*InferenceOutput, *webStats, []InferenceSpec)) {
	t.Helper()
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, ddgPage) }))
	fetch, open := chatPageFetch, resultPageFetch
	t.Cleanup(func() { chatPageFetch, resultPageFetch = fetch, open })
	chatPageFetch = func(_ context.Context, u string, _ bool) (webPage, error) {
		if text, ok := pages[u]; ok {
			return webPage{Title: "T", Text: text}, nil
		}
		return webPage{}, fmt.Errorf("HTTP 404")
	}
	resultPageFetch = func(ctx context.Context, u string) (webPage, error) { return chatPageFetch(ctx, u, false) }
	c := chatController(t)
	return c, func(outs ...*InferenceOutput) (*InferenceOutput, *webStats, []InferenceSpec) {
		t.Helper()
		out, st, err, seen := loopWith(t, c, t.Context(), chatToolset{web: true}, hist("How many lamps are in the lane at https://a.example/p?"), nil, outs...)
		if err != nil {
			t.Fatal(err)
		}
		return out, st, seen
	}
}

func readCall(urls ...string) *InferenceOutput {
	o := &InferenceOutput{}
	for i, u := range urls {
		args, _ := json.Marshal(map[string]string{"url": u})
		o.ToolCalls = append(o.ToolCalls, toolCallOf(fmt.Sprint("r", i), "read_page", string(args)))
	}
	return o
}

// The tool loop checks what the model says against what it read: a figure from nowhere is asked about once, and an answer
// that names no page gets its source.
func TestToolLoopChecksTheAnswer(t *testing.T) {
	pages := map[string]string{"https://a.example/p": "The lane has 77 lamps in all."}
	_, ask := webNode(t, pages)
	out, st, seen := ask(readCall("https://a.example/p"), &InferenceOutput{Text: "There are 99 lamps in the lane."}, &InferenceOutput{Text: "The lane has 77 lamps."})
	if out.Text != "The lane has 77 lamps.\n\nSource: https://a.example/p" || len(seen) != 3 || !strings.Contains(seen[2].Messages[len(seen[2].Messages)-1].Content, "99") {
		t.Errorf("%q after %d requests", out.Text, len(seen))
	}
	if st.pages != 1 || strings.Contains(st.note(), "Read: ") || strings.Contains(st.note(), "none of the pages") {
		t.Errorf("note %q", st.note())
	}
	// The same page twice, once with www.: read once, and counted once.
	fetched := 0
	get := chatPageFetch
	chatPageFetch = func(ctx context.Context, u string, p bool) (webPage, error) { fetched++; return get(ctx, u, p) }
	_, st, seen = ask(readCall("https://a.example/p"), readCall("https://a.example/p#more"), readCall("https://b.example/gone"), &InferenceOutput{Text: "I could not find it."})
	if fetched != 1 || st.pages != 1 || len(st.openedList) != 1 {
		t.Errorf("fetched %d times, %d pages, %q", fetched, st.pages, st.openedList)
	}
	last := seen[3].Messages
	if !strings.Contains(last[len(last)-1].Content, "only an address the person wrote") {
		t.Errorf("a page nobody gave was tried: %q", last[len(last)-1].Content)
	}
	if n := st.note(); !strings.Contains(n, "Read: https://a.example/p.") {
		t.Errorf("note %q", n)
	}
	// A page that cannot be read is said to the model and under the answer.
	delete(pages, "https://a.example/p")
	_, st, seen = ask(readCall("https://a.example/p"), &InferenceOutput{Text: "I do not know."})
	last = seen[1].Messages
	if !strings.Contains(last[len(last)-1].Content, "could not be read (HTTP 404)") || !strings.Contains(st.note(), "HTTP 404") || st.pages != 0 {
		t.Errorf("%q, note %q", last[len(last)-1].Content, st.note())
	}
}

func TestLookupsKeepWhatTheyNeedToCheck(t *testing.T) {
	st := &webStats{}
	st.hadBefore([]ChatMessage{{Role: "system", Content: "rules 11"}, {Role: "user", Content: "old 22 https://old.example/x"}, {Role: "assistant", Content: "33"}, {Role: "user", Content: "new 44"}})
	if st.given != "rules 11\nnew 44\n" || !st.otherText || !st.linkedURLs["old.example/x"] {
		t.Errorf("given %q, other text %v, %v", st.given, st.otherText, st.linkedURLs)
	}
	st = &webStats{}
	if st.hadBefore(hist("one question")); st.otherText {
		t.Error("a first question counts as a longer conversation")
	}
	st = &webStats{carried: true}
	if st.hadBefore(hist("one question")); !st.otherText {
		t.Error("an attached document does not count")
	}

	st = &webStats{searches: 1}
	for i := range 5 {
		st.keep(fmt.Sprintf("https://%d.example/", i), webPage{Title: fmt.Sprint(i), Text: "see https://link.example/" + fmt.Sprint(i)})
	}
	if n := st.note(); !strings.Contains(n, "https://3.example/ and 1 more.") || strings.Contains(n, "https://4.example/") || !strings.Contains(n, "5 pages read") {
		t.Errorf("%q", n)
	}
	st.openedList = st.openedList[:4]
	if n := st.note(); !strings.Contains(n, "https://3.example/.") || strings.Contains(n, "more") {
		t.Errorf("%q", n)
	}
	if !st.linkedURLs["link.example/0"] || !st.linkedURLs["link.example/4"] || st.opened["0.example"] != "0" {
		t.Errorf("%v %v", st.linkedURLs, st.opened)
	}
	st.keep("https://0.example", webPage{Title: "again"})
	if st.pages != 5 || len(st.openedList) != 4 {
		t.Errorf("a page read again counts: %d pages, %q", st.pages, st.openedList)
	}

	// Many pages: old ones make room, and then no figure is called strange, because not every page can be looked at.
	st = &webStats{searches: 1, ask: "how many"}
	for i := range 2*resultsRead + 1 {
		st.keep(fmt.Sprintf("https://%d.example/", i), webPage{Text: "nothing"})
	}
	if len(st.read) != 1 || st.strangeFigures("It is 75.") != nil {
		t.Errorf("%d pages at hand, strange %q", len(st.read), st.strangeFigures("It is 75."))
	}
	st = &webStats{searches: 1, ask: "how many"}
	for i := range 2 * resultsRead {
		st.keep(fmt.Sprintf("https://%d.example/", i), webPage{Text: "nothing"})
	}
	if len(st.read) != 2*resultsRead || !slices.Equal(st.strangeFigures("It is 75."), []string{"75"}) {
		t.Errorf("%d pages at hand, strange %q", len(st.read), st.strangeFigures("It is 75."))
	}
}

// A model without tools gets one search on what was typed, its answer is checked the same way, and a project's or a program's
// figures are nobody's fault.
func TestAnswerAfterOneSearch(t *testing.T) {
	c, _ := webNode(t, nil)
	resultPageFetch = func(context.Context, string) (webPage, error) {
		return webPage{Title: "Lane", Text: "The lane has 77 lamps."}, nil
	}
	var seen []InferenceSpec
	h := hist("How many lamps?\n\n[attached document: SECRET PLAN]")
	h[1].typed, h[1].carried = "How many lamps?", true
	h2, st := c.searchOnce(t.Context(), h, 20_000)
	if st.ask != "How many lamps?" || !st.carried || !st.otherText || !st.tainted() || !strings.Contains(h2[1].Content, "77 lamps") || strings.Contains(h[1].Content, "77") {
		t.Errorf("%+v", st)
	}
	if h2, _ := c.searchOnce(t.Context(), h, 2*resultsRead*300-2); strings.Contains(h2[1].Content, "77 lamps") || !strings.Contains(h2[1].Content, "Web search results") {
		t.Error("pages were read though there is no room for them")
	}
	if h2, _ := c.searchOnce(t.Context(), h, 2*resultsRead*300); !strings.Contains(h2[1].Content, "77 lamps") {
		t.Error("there was just enough room for the pages")
	}
	out, note, err := c.answerWithWeb(t.Context(), scriptedInfer([]*InferenceOutput{{Text: "There are 99 lamps."}, {Text: "The lane has 77 lamps."}}, nil, &seen), "qwen2.5-3b", hist("How many lamps are in the lane?"), 8192, 1024)
	if err != nil || !strings.HasPrefix(out.Text, "The lane has 77 lamps.\n\nSource: http") || len(seen) != 2 || !strings.HasPrefix(note, "Searched the web once with") {
		t.Errorf("%v %+v, %q, %d requests", err, out, note, len(seen))
	}
	if n := chatChars(seen[0].Messages); n > (8192-1024)*3 {
		t.Errorf("a request of %d characters", n)
	}
}

func TestReadingAPageGoesWrong(t *testing.T) {
	big := strings.Repeat("word ", 400)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gone":
			w.WriteHeader(404)
		case "/plain":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "<b>not markup</b>")
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"a":1}`)
		case "/untyped":
			w.Header()["Content-Type"] = nil
			fmt.Fprint(w, "<!doctype html><html><title>U</title><p>untyped</p></html>")
		case "/paywall":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<title>News</title><p>The council met.</p><p>Subscribe to continue reading.</p>")
		case "/robot":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<title>Just a moment...</title><p>Verifying you are human.</p>")
		case "/doc.docx":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(probeDocx("The lamps cost 40 pounds."))
		case "/empty.docx":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(probeDocx(""))
		case "/cut":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Length", "90000")
			fmt.Fprint(w, "<p>half")
		case "/ua":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, r.UserAgent())
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, big)
		}
	}))
	defer srv.Close()
	for path, want := range map[string]string{
		"/plain": "<b>not markup</b>", "/json": `{"a":1}`, "/untyped": "untyped", "/doc.docx": "The lamps cost 40 pounds.",
		"/ua": "Outpost/" + Version + " (+planner web lookup)", "/big": strings.TrimSpace(big),
	} {
		if p, err := fetchWebPage(t.Context(), srv.URL+path, true); err != nil || p.Text != want || p.Walled {
			t.Errorf("%s: %.80q %v", path, p.Text, err)
		}
	}
	for path, want := range map[string]string{"/gone": "404", "/robot": "check for robots", "/empty.docx": "no text", "/cut": "EOF"} {
		if p, err := fetchWebPage(t.Context(), srv.URL+path, true); err == nil || !strings.Contains(err.Error(), want) || p.Text != "" || p.Title != "" {
			t.Errorf("%s: %+v %v", path, p, err)
		}
	}
	if p, err := fetchWebPage(t.Context(), srv.URL+"/paywall", true); err != nil || !p.Walled || p.Title != "News" {
		t.Errorf("%+v %v", p, err)
	}
	for _, u := range []string{"", "ftp://a.example/", "file:///etc/passwd", "http://", "://", "http:///x"} {
		if _, err := fetchWebPage(t.Context(), u, true); err == nil || !strings.Contains(err.Error(), "not a web link") {
			t.Errorf("%q: %v", u, err)
		}
	}
	if _, err := fetchWebPage(t.Context(), srv.URL+"/plain", false); err != errBlockedAddr {
		t.Errorf("an address on this machine: %v", err)
	}
	// The limits: a page is cut there, a document that is one byte larger is refused.
	if p, err := fetchWebPageMax(t.Context(), srv.URL+"/big", true, 100, 100); err != nil || len(p.Text) != 99 {
		t.Errorf("%d characters, %v", len(p.Text), err)
	}
	size := int64(len(probeDocx("The lamps cost 40 pounds.")))
	if _, err := fetchWebPageMax(t.Context(), srv.URL+"/doc.docx", true, 100, size); err != nil {
		t.Error(err)
	}
	if _, err := fetchWebPageMax(t.Context(), srv.URL+"/doc.docx", true, 100, size-1); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Error(err)
	}
	if len(webPageSlots) != 0 {
		t.Errorf("%d places are still taken", len(webPageSlots))
	}

	var p webPage
	if p.setText(" " + strings.Repeat("x", webPageMaxText) + " "); p.Overlong || len(p.Text) != webPageMaxText {
		t.Error("a page of just the limit counts as cut")
	}
	if p.setText(strings.Repeat("x", webPageMaxText+1)); !p.Overlong || len(p.Text) != webPageMaxText || !strings.Contains(p.forModel("", 0, 4000), "which is as far as it was read") {
		t.Error("a page over the limit is not said to be cut")
	}
}

func TestPageDatesThatDisagree(t *testing.T) {
	swap(t, chatClock, func() time.Time { return time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC) })
	meta := func(name, value string) string { return `<meta name="` + name + `" content="` + value + `">` }
	for in, want := range map[string]string{
		meta("date", "2024-01-01") + meta("pubdate", "2023-01-01"):                                       "Published: 1 January 2024\n", // the first one counts
		meta("last-modified", "2024-05-01") + meta("datemodified", "2025-01-01"):                         "Last changed: 1 May 2024\n",
		meta("date", "2024-06-01") + meta("last-modified", "2024-05-01"):                                 "Published: 1 June 2024\n", // changed before it was published: no
		meta("DC.date", "20240131"):                                                                      "Published: 31 January 2024\n",
		meta("dcterms.created", "2024/01/31"):                                                            "Published: 31 January 2024\n",
		meta("date", "Wed, 31 Jan 2024 10:00:00 GMT"):                                                    "Published: 31 January 2024\n",
		meta("date", "Wed, 31 Jan 2024 10:00:00 +0100"):                                                  "Published: 31 January 2024\n",
		meta("date", "1990-12-31"):                                                                       "",
		meta("date", "1991-01-01"):                                                                       "Published: 1 January 1991\n",
		meta("date", "2026-12-25"):                                                                       "Published: 25 December 2026\n", // another time zone's today
		meta("date", "2026-12-26"):                                                                       "",
		meta("date", "2024"):                                                                             "",
		meta("date", "") + `<script>{"datePublished":"2022-02-02"}</script>`:                             "Published: 2 February 2022\n",
		`<title>` + strings.Repeat("t", 200) + `</title>`:                                                "",
		`<meta property="og:updated_time" content="2024-05-01T00:00:00Z"><meta itemprop=date content=x>`: "Last changed: 1 May 2024\n",
	} {
		var p webPage
		p.Date, p.Changed = htmlDate(in)
		if p.head() != want {
			t.Errorf("%s: %q, want %q", in, p.head(), want)
		}
	}
	if n := len([]rune(htmlTitle(`<title>` + strings.Repeat("t", 200) + `</title>`))); n > 151 {
		t.Errorf("a title of %d letters", n)
	}
	if got := htmlTitle("<title>\n A &lt;b&gt; <i>x</i>\n</title>"); got != "A <b> x" {
		t.Errorf("%q", got)
	}
}
