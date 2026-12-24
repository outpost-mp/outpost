package main

// "Download models from": where the controller and nodes fetch Hugging Face style model files.
// Empty means huggingface.co. Any address that serves the same API and file paths works (a
// mirror, a caching proxy). The Hugging Face token is sent only to huggingface.co itself.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// cleanModelSource validates the setting and returns it without a trailing slash ("" resets).
func cleanModelSource(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("the download address must start with http:// or https://, for example https://mirror.example.com")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the download address cannot contain a password, query or fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// modelBase is the address models are downloaded from now.
func (c *Controller) modelBase() string {
	c.mu.Lock()
	s := c.settings.ModelSource
	c.mu.Unlock()
	return modelBaseOf(s)
}

func modelBaseOf(setting string) string {
	if setting != "" {
		return setting
	}
	return hfBase()
}

// tokenFor says whether the Hugging Face token may be sent to base: only to Hugging Face itself.
func tokenFor(base string) bool { return base == hfBase() }

// hfTokenFor is the Hugging Face token when base is Hugging Face itself, else "": a mirror never gets it.
func (c *Controller) hfTokenFor(base string) string {
	if !tokenFor(base) {
		return ""
	}
	return c.hfToken()
}

// hfTokenForNode is the token a node is sent with a download of its own: only when a file cannot be had without
// it. The controller asks for every file without the token first; an open model answers for all of them, and then
// no node ever holds the token. A gated or private repository refuses at least one (401, 403, or 404 for a private
// one; its licence file may still be open, so one file does not speak for the rest), and the node that fetches it
// gets the token, in memory, for that download. When a question itself fails, or is answered in any other way
// (a server that takes no HEAD, too many requests), the token is sent, as before: a download must not fail because
// of a check.
func (c *Controller) hfTokenForNode(ctx context.Context, base string, files []ModelFetchFile) string {
	tok := c.hfTokenFor(base)
	if tok == "" || len(files) == 0 {
		return tok
	}
	hctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer cl.CloseIdleConnections()
	for _, f := range files {
		req, err := http.NewRequestWithContext(hctx, "HEAD", f.URL, nil)
		if err != nil {
			return tok
		}
		resp, err := cl.Do(req)
		if err != nil {
			return tok
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 && resp.StatusCode/100 != 3 {
			return tok
		}
	}
	return ""
}

// srcName names the server of base in messages: "Hugging Face" for Hugging Face, else its host.
func srcName(base string) string {
	if base == hfBase() {
		return "Hugging Face"
	}
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		return u.Host
	}
	return base
}

type sourceKey struct{}

// withSourceName makes download errors name the server ("example.com: 404 Not Found") instead of Hugging Face.
func withSourceName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, sourceKey{}, name)
}

func sourceName(ctx context.Context) string {
	if s, ok := ctx.Value(sourceKey{}).(string); ok && s != "" {
		return s
	}
	return "Hugging Face"
}
