package main

// "Add from link": the controller downloads a page or a PDF/Word/text file from a link and hands it
// back as an upload (name plus base64 data), so it joins the message like a 📎 document and goes
// through the same reader. It uses the web-lookup client: internal addresses are refused unless
// Settings allows them, and redirects to them are refused too. YouTube links give the video's captions
// (chat_docs_youtube.go).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
)

var reTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// fetchURLDoc downloads raw and returns a file name and its bytes. Web pages become .txt (readable text,
// not cut to webMaxText); PDF and office files keep their type so the document reader handles them.
func fetchURLDoc(ctx context.Context, raw string, allowPrivate bool, maxBytes int64) (string, []byte, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", nil, errors.New("not a web link: it must start with http:// or https://")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*webTimeout)
	defer cancel()
	if name, data, ok, err := fetchYouTubeDoc(ctx, u, allowPrivate); ok {
		return name, data, err
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("User-Agent", "Outpost/"+Version+" (+chat link)")
	req.Header.Set("Accept", "application/pdf,text/html,text/plain,text/markdown,application/json;q=0.8,*/*;q=0.1")
	cl := webClient(allowPrivate)
	cl.Timeout = 4 * webTimeout
	resp, err := cl.Do(req)
	if err != nil {
		if errors.Is(err, errBlockedAddr) || strings.Contains(err.Error(), errBlockedAddr.Error()) {
			return "", nil, errBlockedAddr
		}
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", nil, fmt.Errorf("the link answered %s", httpSays(resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", nil, err
	}
	if int64(len(body)) > maxBytes {
		return "", nil, fmt.Errorf("the file is larger than %d MB", maxBytes>>20)
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	final := resp.Request.URL
	base := path.Base(final.Path)
	if base == "." || base == "/" {
		base = ""
	}
	if i := strings.LastIndex(base, "."); i < 0 || docKind(base) == "" && !isTextFile(base) {
		base = strings.TrimSuffix(base, path.Ext(base)) // extension will be chosen below
	}
	isPDF := ct == "application/pdf" || (ct != "text/html" && strings.HasPrefix(string(body), "%PDF-"))
	switch {
	case isPDF:
		if base == "" {
			base = final.Hostname()
		}
		return strings.TrimSuffix(base, ".pdf") + ".pdf", body, nil
	case docKind(path.Base(final.Path)) != "" && !strings.HasPrefix(ct, "text/html"):
		return path.Base(final.Path), body, nil // docx, xlsx, pptx, odt, rtf, epub, zip, csv by name
	case officeTypes[ct] != "": // by type: /download?id=7
		return officeName(firstNonEmpty(base, final.Hostname())+"."+officeTypes[ct], body), body, nil
	case !isZip(body) && (ct == "" || strings.HasPrefix(ct, "text/") || strings.Contains(ct, "json") || strings.Contains(ct, "xml")):
		text := pageText(body, resp.Header.Get("Content-Type"))
		name := base
		page := false
		if strings.Contains(ct, "html") || (ct == "" && strings.Contains(text[:min(len(text), 512)], "<html")) {
			if m := reTitle.FindStringSubmatch(text); m != nil {
				if t := strings.TrimSpace(reSpace.ReplaceAllString(html.UnescapeString(m[1]), " ")); t != "" {
					name = t
				}
			}
			text, page = htmlToText(text), true
		}
		if name == "" {
			name = final.Hostname()
		}
		name = strings.Map(func(r rune) rune {
			if strings.ContainsRune(`/\:*?"<>|`, r) || r < 32 {
				return '-'
			}
			return r
		}, name)
		if r := []rune(name); len(r) > 60 {
			name = string(r[:60])
		}
		// A page about report.pdf holds text, whatever its title or address ends with.
		if docKind(name) == "" && !isTextFile(name) || page && docKind(name) != "" {
			name = strings.TrimSpace(name) + ".txt"
		}
		return name, []byte(strings.TrimSpace(text)), nil
	}
	return "", nil, fmt.Errorf("that link is a %s file; use a page, PDF, Word, Excel, PowerPoint, RTF, EPUB, zip or text file", firstNonEmpty(ct, "binary"))
}

// handleChatDocURL: POST /api/chats/doc-url {url}. Returns {name, size, data} like a file the browser read itself.
func (c *Controller) handleChatDocURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeJSON(w, 400, map[string]string{"error": "paste a link"})
		return
	}
	allow := c.webPrivateAllowedFor(c.me(r).ID)
	name, data, err := fetchURLDoc(r.Context(), req.URL, allow, maxChatDocBytes)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if len(data) == 0 {
		writeJSON(w, 400, map[string]string{"error": "the link had no text"})
		return
	}
	writeJSON(w, 200, map[string]any{"name": name, "size": len(data), "data": "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString(data), "web": true})
}
