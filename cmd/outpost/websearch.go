package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

// Built-in web search for local models. The controller runs the search itself, inside the binary:
// a SearXNG server when its address is saved in Settings, DuckDuckGo's plain-HTML results page (no
// key; unofficial, so it can be rate limited or answer with a CAPTCHA, which is common from server
// and VPN addresses), Mojeek's results page (no key), then the Brave Search API when a key is saved. Nothing here
// costs money through Outpost, so nothing is written to the spending ledger.
const (
	searchMaxResults = 6
	searchMaxBody    = 1 << 20
	searchTimeout    = 12 * time.Second

	ddgBlockedFor = 10 * time.Minute // after a CAPTCHA or rate limit, skip it for this long
)

// ddgGap is the least time between two DuckDuckGo requests (a variable so tests need not wait).
var ddgGap = 1500 * time.Millisecond

var (
	ddgURL    = "https://html.duckduckgo.com/html/"
	braveURL  = "https://api.search.brave.com/res/v1/web/search"
	mojeekURL = "https://www.mojeek.com/search"
	// searchAllowPrivate is only set by tests, which talk to a local stub.
	searchAllowPrivate = false
)

// errSearchBlocked means the engine refused (CAPTCHA, rate limit, an unreadable page).
var errSearchBlocked = errors.New("the search site blocked the request or is limiting it: wait a few minutes, or set another search service under Settings")

type searchResult struct {
	Title   string
	URL     string
	Snippet string
}

var searchState struct {
	sync.Mutex
	last         time.Time // start of the latest booked DuckDuckGo request
	blockedUntil time.Time
	noNetUntil   time.Time // no engine could be reached a moment ago: say so at once until then
	noNetWith    string    // the engines that was found with; other settings ask again
}

const (
	noNetFor        = 30 * time.Second // how long that is remembered; a chat often searches several times in a row
	noNetEngineWait = 5 * time.Second  // for connecting to the next engine, once one could not be reached
)

var errNotConnected = errors.New("no connection came up")

var errNoSearchNet = errors.New("none of the search services could be reached, so the controller's internet connection seems to be down: try again when it is back")

func (c *Controller) braveKey() string {
	c.mu.Lock()
	enc := c.settings.BraveKeyEnc
	c.mu.Unlock()
	k, _ := c.decrypt(enc)
	return k
}

// searchHint is what the person can do when every engine failed.
const searchHint = " To fix it, open Settings (#/settings), card Web search, and either enter the address of a SearXNG server or save a Brave Search API key."

// webSearch runs one query through the engines in turn and returns the results and the engine that
// answered: a SearXNG server (when its address is saved), DuckDuckGo, Mojeek (no key), then Brave
// (when a key is saved). An engine that answers with zero results still counts as answering.
func (c *Controller) webSearch(ctx context.Context, query string) ([]searchResult, string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, "", errors.New("empty search query")
	}
	engines := c.searxngURL() + " " + ddgURL + " " + mojeekURL + " " + strconv.FormatBool(c.braveKey() != "")
	searchState.Lock()
	noNet := searchState.noNetWith == engines && time.Now().Before(searchState.noNetUntil)
	searchState.Unlock()
	if noNet {
		return nil, "", errNoSearchNet
	}
	var fails []string
	down, skipped := 0, 0 // engines that could not be reached at all, and not asked
	note := func(name string, err error) {
		fails = append(fails, name+": "+err.Error())
		if netguard.NeverSent(err) || errors.Is(err, errNotConnected) { // not: a slow answer
			down++
		}
	}
	// ask runs one engine; after a public one that could not be reached the next has less time to connect.
	outside := false
	ask := func(search func(ctx context.Context) ([]searchResult, error)) ([]searchResult, error) {
		if !outside {
			before := time.Now()
			res, err := search(ctx)
			outside = netguard.NeverSent(err) && time.Since(before) > time.Second
			return res, err
		}
		ectx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		timer := time.AfterFunc(noNetEngineWait, func() { cancel(errNotConnected) })
		defer timer.Stop()
		res, err := search(httptrace.WithClientTrace(ectx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { timer.Stop() }}))
		if err != nil && context.Cause(ectx) == errNotConnected {
			err = errNotConnected
		}
		return res, err
	}
	if sx := c.searxngURL(); sx != "" {
		res, err := searxSearch(ctx, sx, query)
		if err == nil {
			return res, "SearXNG", nil
		}
		note("SearXNG", err)
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
	}
	searchState.Lock()
	skip := time.Now().Before(searchState.blockedUntil)
	searchState.Unlock()
	if skip {
		fails = append(fails, "DuckDuckGo: skipped, it blocked us a moment ago")
		skipped = 1
	} else {
		res, err := ask(func(ctx context.Context) ([]searchResult, error) { return ddgSearch(ctx, query) })
		if err == nil {
			return res, "DuckDuckGo", nil
		}
		note("DuckDuckGo", err)
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
	}
	res, err := ask(func(ctx context.Context) ([]searchResult, error) { return mojeekSearch(ctx, query) })
	if err == nil && len(res) > 0 {
		return res, "Mojeek", nil
	}
	if err == nil {
		err = errors.New("no results: try other words")
	}
	note("Mojeek", err)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if brave := c.braveKey(); brave != "" {
		res, err := ask(func(ctx context.Context) ([]searchResult, error) { return braveSearch(ctx, brave, query) })
		if err == nil {
			return res, "Brave", nil
		}
		note("Brave", err)
	}
	if down > 0 && down+skipped == len(fails) {
		searchState.Lock()
		searchState.noNetUntil, searchState.noNetWith = time.Now().Add(noNetFor), engines
		searchState.Unlock()
		return nil, "", errNoSearchNet
	}
	return nil, "", errors.New("web search failed (" + strings.Join(fails, "; ") + ")." + searchHint)
}

func (c *Controller) searxngURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.SearxngURL
}

// normSearxngURL checks the saved address: empty, or an http(s) URL without credentials.
func normSearxngURL(s string) (string, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", errors.New("the SearXNG address must look like https://search.example.local")
	}
	return s, nil
}

// searxSearch asks a SearXNG instance for JSON results (the instance must allow the json format).
// It is the person's own server, so private addresses are allowed.
func searxSearch(ctx context.Context, base, query string) ([]searchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	q := url.Values{"q": {query}, "format": {"json"}}
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/search?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Outpost/"+Version)
	resp, err := webClient(true).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, searchMaxBody))
	if resp.StatusCode == 403 {
		return nil, errors.New("HTTP 403 (the server may not allow the json format: add json to search.formats in its settings.yml)")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s", httpSays(resp.StatusCode))
	}
	var v struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, errors.New("the search service gave an answer that cannot be read: check its address under Settings")
	}
	var out []searchResult
	for _, r := range v.Results {
		if !strings.HasPrefix(r.URL, "http") {
			continue
		}
		out = append(out, searchResult{Title: cleanSnippet(r.Title), URL: r.URL, Snippet: cleanSnippet(r.Content)})
		if len(out) == searchMaxResults {
			break
		}
	}
	return out, nil
}

var (
	reMojeekLink = regexp.MustCompile(`(?is)<a\b[^>]*\bclass="[^"]*\btitle\b[^"]*"[^>]*>(.*?)</a>`)
	reMojeekSnip = regexp.MustCompile(`(?is)<p\b[^>]*\bclass="[^"]*\bs\b[^"]*"[^>]*>(.*?)</p>`)
)

// mojeekSearch scrapes Mojeek's plain results page (own index, no key, tolerant of server IPs).
func mojeekSearch(ctx context.Context, query string) ([]searchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", mojeekURL+"?"+url.Values{"q": {query}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Language", "en-US,en;q=0.8")
	resp, err := searchClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, searchMaxBody))
	if resp.StatusCode == 403 || resp.StatusCode == 429 {
		return nil, errSearchBlocked
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s", httpSays(resp.StatusCode))
	}
	return parseMojeek(string(body)), nil
}

func parseMojeek(page string) []searchResult {
	links := reMojeekLink.FindAllStringSubmatchIndex(page, -1)
	snips := reMojeekSnip.FindAllStringSubmatchIndex(page, -1)
	var out []searchResult
	for i, m := range links {
		hm := reHref.FindStringSubmatch(page[m[0]:m[1]])
		if hm == nil {
			continue
		}
		target := html.UnescapeString(hm[1])
		if !strings.HasPrefix(target, "http") || strings.Contains(target, "mojeek.com/") {
			continue
		}
		end := len(page)
		if i+1 < len(links) {
			end = links[i+1][0]
		}
		snippet := ""
		for _, s := range snips {
			if s[0] >= m[1] && s[0] < end {
				snippet = cleanSnippet(page[s[2]:s[3]])
				break
			}
		}
		out = append(out, searchResult{Title: cleanSnippet(page[m[2]:m[3]]), URL: target, Snippet: snippet})
		if len(out) == searchMaxResults {
			break
		}
	}
	return out
}

func searchClient() *http.Client { return webClient(searchAllowPrivate) }

var (
	reDDGLink    = regexp.MustCompile(`(?is)<a\b[^>]*\bclass="[^"]*\bresult__a\b[^"]*"[^>]*>(.*?)</a>`)
	reDDGSnippet = regexp.MustCompile(`(?is)<a\b[^>]*\bclass="[^"]*\bresult__snippet\b[^"]*"[^>]*>(.*?)</a>`)
	reHref       = regexp.MustCompile(`(?is)\bhref="([^"]*)"`)
)

// ddgSearch scrapes DuckDuckGo's HTML results page.
func ddgSearch(ctx context.Context, query string) ([]searchResult, error) {
	// Requests start at least ddgGap apart, so a burst does not trip the rate limit. The lock is
	// held only to book a start time, never while waiting or during the request, so a stopped
	// chat does not wait behind other searches.
	searchState.Lock()
	start := time.Now()
	if next := searchState.last.Add(ddgGap); next.After(start) {
		start = next
	}
	searchState.last = start
	searchState.Unlock()
	if wait := time.Until(start); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	form := url.Values{"q": {query}}
	req, _ := http.NewRequestWithContext(ctx, "POST", ddgURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Language", "en-US,en;q=0.8")
	req.Header.Set("Referer", "https://html.duckduckgo.com/")
	resp, err := searchClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, searchMaxBody))
	page := string(body)
	res := parseDDG(page)
	// The page repeats the question and quotes others, so with results on it the words of a robot check are only quoted.
	if resp.StatusCode == 202 || resp.StatusCode == 403 || resp.StatusCode == 429 || len(res) == 0 && ddgChallenge(page) {
		searchState.Lock()
		searchState.blockedUntil = time.Now().Add(ddgBlockedFor)
		searchState.Unlock()
		return nil, errSearchBlocked
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s", httpSays(resp.StatusCode))
	}
	if len(res) == 0 && !strings.Contains(page, "no-results") && !strings.Contains(page, "No results") {
		return nil, errors.New("the results page could not be read (its layout may have changed)")
	}
	return res, nil
}

func ddgChallenge(page string) bool {
	return strings.Contains(page, "anomaly-modal") || strings.Contains(page, "bots use DuckDuckGo too") ||
		strings.Contains(page, "g-recaptcha") || strings.Contains(page, "challenge-form")
}

// parseDDG extracts organic results (not ads) from the HTML results page.
func parseDDG(page string) []searchResult {
	links := reDDGLink.FindAllStringSubmatchIndex(page, -1)
	snips := reDDGSnippet.FindAllStringSubmatchIndex(page, -1)
	var out []searchResult
	for i, m := range links {
		tag := page[m[0]:m[1]]
		hm := reHref.FindStringSubmatch(tag)
		if hm == nil {
			continue
		}
		target := ddgTarget(html.UnescapeString(hm[1]))
		if target == "" {
			continue
		}
		end := len(page)
		if i+1 < len(links) {
			end = links[i+1][0]
		}
		snippet := ""
		for _, s := range snips {
			if s[0] >= m[1] && s[0] < end {
				snippet = cleanSnippet(page[s[2]:s[3]])
				break
			}
		}
		out = append(out, searchResult{Title: cleanSnippet(page[m[2]:m[3]]), URL: target, Snippet: snippet})
		if len(out) == searchMaxResults {
			break
		}
	}
	return out
}

// ddgTarget unwraps DuckDuckGo's redirect link (//duckduckgo.com/l/?uddg=<url>). Ads and links that
// are not plain http(s) pages come back empty.
func ddgTarget(href string) string {
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if strings.HasSuffix(u.Hostname(), "duckduckgo.com") {
		if u.Path == "/y.js" {
			return "" // advertisement
		}
		t := u.Query().Get("uddg")
		if t == "" {
			return ""
		}
		if u, err = url.Parse(t); err != nil {
			return ""
		}
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || strings.HasSuffix(u.Hostname(), "duckduckgo.com") {
		return ""
	}
	return u.String()
}

func cleanSnippet(s string) string {
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

// braveSearch calls the Brave Search API (X-Subscription-Token).
func braveSearch(ctx context.Context, key, query string) ([]searchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	q := url.Values{"q": {query}, "count": {fmt.Sprint(searchMaxResults)}}
	req, _ := http.NewRequestWithContext(ctx, "GET", braveURL+"?"+q.Encode(), nil)
	req.Header.Set("X-Subscription-Token", key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Outpost/"+Version)
	resp, err := searchClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, searchMaxBody))
	switch resp.StatusCode {
	case 200:
	case 401, 403, 422:
		return nil, errors.New("the key was refused: check it under Settings")
	case 429:
		return nil, errors.New("its rate limit or monthly quota is reached: wait, or check your plan there")
	default:
		return nil, fmt.Errorf("%s", httpSays(resp.StatusCode))
	}
	var v struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, errors.New("the search service gave an answer that cannot be read: check its address under Settings")
	}
	var out []searchResult
	for _, r := range v.Web.Results {
		if !strings.HasPrefix(r.URL, "http") {
			continue
		}
		out = append(out, searchResult{Title: cleanSnippet(r.Title), URL: r.URL, Snippet: cleanSnippet(r.Description)})
		if len(out) == searchMaxResults {
			break
		}
	}
	return out, nil
}

// formatResults is what the model reads.
func formatResults(res []searchResult) string {
	if len(res) == 0 {
		return "No results."
	}
	var b strings.Builder
	for i, r := range res {
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, r.Title, r.URL)
		if r.Snippet != "" {
			fmt.Fprintf(&b, "   %s\n", r.Snippet)
		}
	}
	return b.String()
}
