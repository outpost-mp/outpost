package main

// "Add from a URL" on the Models page: the controller downloads a
// .gguf file (or a split model's parts) from any http(s) address and stores it like other controller models.
// The address is probed first (size, file name, GGUF magic) so the page can show what will be downloaded.
// Safety: http(s) only; no credentials in the address; every connection, including redirects and DNS
// answers, is checked by the dialer and refused when it is on the local network unless the user allowed it
// (webClient, internal/netguard also applies local-only mode); the HF token is never sent.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// urlClient is the HTTP client for a URL download: guarded dialer, redirects limited, no overall timeout
// (a download takes as long as it takes; downloadAttempt has its own stall timer).
func urlClient(allowLocal bool) *http.Client {
	cl := webClient(allowLocal)
	cl.Timeout = 0
	if tr, ok := cl.Transport.(*http.Transport); ok {
		tr.ResponseHeaderTimeout = time.Minute
	}
	return cl
}

func urlHost(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// checkModelURL accepts http(s) addresses without credentials.
func checkModelURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("the address must start with http:// or https://")
	}
	if u.User != nil {
		return nil, errors.New("the address cannot contain a user name or password")
	}
	return u, nil
}

type urlProbeResult struct {
	Bytes int64  `json:"bytes"`
	File  string `json:"file"`
	URL   string `json:"url"`
}

var urlFileSafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// probeURL asks for the first four bytes of the file: that gives the size (Content-Range, or
// Content-Length when the server ignores Range), the file name (Content-Disposition or the last path
// segment after redirects) and the GGUF magic, without downloading the file.
func probeURL(ctx context.Context, client *http.Client, raw string) (urlProbeResult, error) {
	u, err := checkModelURL(raw)
	if err != nil {
		return urlProbeResult{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(pctx, "GET", u.String(), nil)
	req.Header.Set("Range", "bytes=0-3")
	req.Header.Set("User-Agent", "Outpost/"+Version)
	resp, err := client.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), errBlockedAddr.Error()) {
			return urlProbeResult{}, errors.New("that address is on your local network or is internal; tick \"Allow addresses on my local network\" if you meant it")
		}
		return urlProbeResult{}, fmt.Errorf("%s: %w", u.Host, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return urlProbeResult{}, fmt.Errorf("%s: %s", u.Host, httpSays(resp.StatusCode))
	}
	var size int64
	if resp.StatusCode == http.StatusPartialContent {
		if i := strings.LastIndex(resp.Header.Get("Content-Range"), "/"); i >= 0 {
			size, _ = strconv.ParseInt(resp.Header.Get("Content-Range")[i+1:], 10, 64)
		}
	} else {
		size = resp.ContentLength
	}
	if size <= 0 {
		return urlProbeResult{}, errors.New("the server did not say how big the file is")
	}
	var magic [4]byte
	if _, err := io.ReadFull(resp.Body, magic[:]); err != nil || string(magic[:]) != "GGUF" {
		return urlProbeResult{}, errors.New("that address is not a GGUF model file (it does not start with GGUF)")
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	if name == "" && resp.Request != nil {
		name = path.Base(resp.Request.URL.Path)
		if un, err := url.PathUnescape(name); err == nil {
			name = un
		}
	}
	name = strings.Trim(urlFileSafe.ReplaceAllString(path.Base(name), "-"), "-.")
	if !strings.HasSuffix(strings.ToLower(name), ".gguf") {
		return urlProbeResult{}, errors.New("the file name does not end in .gguf")
	}
	if !validName(name) {
		return urlProbeResult{}, errors.New("the file name is too long or has unusual characters")
	}
	return urlProbeResult{Bytes: size, File: name, URL: u.String()}, nil
}

var urlSplitRe = regexp.MustCompile(`-(\d{5})-of-(\d{5})\.gguf`)

// probeModelURL probes a URL and, when it is part 1 of a split model, the other parts at the same address
// with the part number replaced.
func probeModelURL(ctx context.Context, client *http.Client, raw string) ([]urlProbeResult, error) {
	first, err := probeURL(ctx, client, raw)
	if err != nil {
		return nil, err
	}
	m := urlSplitRe.FindStringSubmatch(raw)
	if m == nil {
		return []urlProbeResult{first}, nil
	}
	idx, _ := strconv.Atoi(m[1])
	total, _ := strconv.Atoi(m[2])
	if total < 2 || total > 64 || idx != 1 {
		if total >= 2 && idx != 1 {
			return nil, errors.New("this is one part of a split model: give the address of part 1 (…-00001-of-" + m[2] + ".gguf) and the others are found")
		}
		return []urlProbeResult{first}, nil
	}
	out := []urlProbeResult{first}
	names := map[string]bool{first.File: true}
	for i := 2; i <= total; i++ {
		part := strings.Replace(raw, m[0], fmt.Sprintf("-%05d-of-%05d.gguf", i, total), 1)
		p, err := probeURL(ctx, client, part)
		if err != nil {
			return nil, fmt.Errorf("part %d of %d: %w", i, total, err)
		}
		if names[p.File] {
			return nil, fmt.Errorf("part %d of %d would be saved under the name %s, like another part", i, total, p.File)
		}
		names[p.File] = true
		out = append(out, p)
	}
	return out, nil
}

// handleURLCheck tells the page what an address holds before anything is downloaded.
func (c *Controller) handleURLCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL        string `json:"url"`
		AllowLocal bool   `json:"allow_local"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	parts, err := probeModelURL(r.Context(), urlClient(req.AllowLocal), req.URL)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var total int64
	for _, p := range parts {
		total += p.Bytes
	}
	c.mu.Lock()
	fits := c.rateFitsLocked(c.nodeFitsLocked(needOf("", total, 8192, nil)), "", total, 8192, nil)
	c.mu.Unlock()
	writeJSON(w, 200, map[string]any{"host": urlHost(req.URL), "file": parts[0].File, "bytes": total, "parts": parts, "name": modelNameFromFile(parts[0].File),
		"fits": fits, "disk_free": diskFree(c.modelsStoreDir())})
}

var sha256Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// prepareURLModel fills m for a URL download: checks the address again (the page's answer is not trusted),
// names the model and records the URLs. The download itself runs in startModelWorkLocked.
func (c *Controller) prepareURLModel(ctx context.Context, m *ModelRec, raw, sum, name string, allowLocal bool) error {
	sum = strings.TrimSpace(sum)
	if sum != "" && !sha256Re.MatchString(sum) {
		return errors.New("the SHA-256 is 64 hexadecimal characters")
	}
	parts, err := probeModelURL(ctx, urlClient(allowLocal), raw)
	if err != nil {
		return err
	}
	if sum != "" && len(parts) > 1 {
		return errors.New("a SHA-256 can be checked for a single file only; leave it empty for a split model")
	}
	m.Storage, m.Source, m.AllowLocal = "controller", "url", allowLocal
	if sum != "" {
		if _, err := hex.DecodeString(sum); err != nil {
			return errors.New("the SHA-256 is 64 hexadecimal characters")
		}
		m.WantSHA = strings.ToLower(sum)
	}
	var total int64
	for _, p := range parts {
		m.HFFiles = append(m.HFFiles, p.File)
		m.SourceURLs = append(m.SourceURLs, p.URL)
		total += p.Bytes
	}
	m.BytesTotal = total
	m.Name = name
	if m.Name == "" {
		m.Name = modelNameFromFile(parts[0].File)
	}
	m.Label = urlHost(raw) + " · " + parts[0].File
	return nil
}
