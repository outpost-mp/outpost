package main

// "Add from link" for YouTube: a watch link becomes a text document holding the video's captions. This is
// best effort and uses no key: the watch page lists its caption tracks, the best one is fetched as JSON.
// It stops with a plain message when the video has no captions or YouTube changes its page.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var (
	ytWatchBase = "https://www.youtube.com"
	// ytHostOK says whether host is YouTube's; the caption address in a page is only followed when it is.
	ytHostOK = func(host string) bool {
		host = strings.ToLower(host)
		return host == "youtube.com" || strings.HasSuffix(host, ".youtube.com")
	}
)

// youtubeID returns the video id of a YouTube link (watch, youtu.be, shorts, embed, live) or "".
func youtubeID(u *url.URL) string {
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	id := ""
	switch {
	case h == "youtu.be":
		id = strings.Trim(u.Path, "/")
	case h == "youtube.com" || h == "m.youtube.com" || h == "music.youtube.com":
		if strings.HasPrefix(u.Path, "/watch") {
			id = u.Query().Get("v")
		}
		for _, p := range []string{"/shorts/", "/embed/", "/live/"} {
			if strings.HasPrefix(u.Path, p) {
				id = strings.Trim(strings.TrimPrefix(u.Path, p), "/")
			}
		}
	}
	if i := strings.IndexAny(id, "/&?"); i >= 0 {
		id = id[:i]
	}
	if len(id) < 6 || len(id) > 20 || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
		return ""
	}
	return id
}

type ytTrack struct {
	BaseURL string `json:"baseUrl"`
	Lang    string `json:"languageCode"`
	Kind    string `json:"kind"` // "asr" for automatic captions
}

// ytPickTrack prefers a person-written English track, then any English one, then the first.
func ytPickTrack(tracks []ytTrack) *ytTrack {
	var best *ytTrack
	score := -1
	for i := range tracks {
		s := 0
		if strings.HasPrefix(tracks[i].Lang, "en") {
			s += 2
		}
		if tracks[i].Kind != "asr" {
			s++
		}
		if s > score {
			best, score = &tracks[i], s
		}
	}
	return best
}

// ytTracksFromPage reads the caption tracks listed in a watch page.
func ytTracksFromPage(page string) []ytTrack {
	i := strings.Index(page, `"captionTracks":`)
	if i < 0 {
		return nil
	}
	var tracks []ytTrack
	if err := json.NewDecoder(strings.NewReader(page[i+len(`"captionTracks":`):])).Decode(&tracks); err != nil {
		return nil
	}
	return tracks
}

// ytFormatCaptions turns json3 caption events into paragraphs of about 30 seconds, each starting with its time.
func ytFormatCaptions(raw []byte) (string, error) {
	var doc struct {
		Events []struct {
			Start int64 `json:"tStartMs"`
			Segs  []struct {
				Text string `json:"utf8"`
			} `json:"segs"`
		} `json:"events"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", errors.New("YouTube sent captions in a form Outpost cannot read: paste the transcript instead")
	}
	var out strings.Builder
	var para strings.Builder
	paraStart := int64(-1)
	flush := func() {
		if t := strings.TrimSpace(para.String()); t != "" {
			s := paraStart / 1000
			fmt.Fprintf(&out, "[%d:%02d] %s\n\n", s/60, s%60, t)
		}
		para.Reset()
		paraStart = -1
	}
	for _, e := range doc.Events {
		var line strings.Builder
		for _, s := range e.Segs {
			line.WriteString(s.Text)
		}
		t := strings.TrimSpace(strings.ReplaceAll(line.String(), "\n", " "))
		if t == "" {
			continue
		}
		if paraStart >= 0 && e.Start-paraStart >= 30000 {
			flush()
		}
		if paraStart < 0 {
			paraStart = e.Start
		}
		para.WriteString(t + " ")
	}
	flush()
	return strings.TrimSpace(out.String()), nil
}

func ytGet(ctx context.Context, cl *http.Client, u string, max int64) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Outpost/"+Version+")")
	req.Header.Set("Accept-Language", "en")
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("YouTube answered %s", httpSays(resp.StatusCode))
	}
	return io.ReadAll(io.LimitReader(resp.Body, max))
}

// fetchYouTubeDoc returns a name and the transcript text for a YouTube link; ok is false when the link is not
// a YouTube video, so the caller treats it as an ordinary page.
func fetchYouTubeDoc(ctx context.Context, u *url.URL, allowPrivate bool) (name string, data []byte, ok bool, err error) {
	id := youtubeID(u)
	if id == "" {
		return "", nil, false, nil
	}
	cl := webClient(allowPrivate)
	cl.Timeout = 4 * webTimeout
	page, err := ytGet(ctx, cl, ytWatchBase+"/watch?v="+url.QueryEscape(id)+"&hl=en", 4<<20)
	if err != nil {
		return "", nil, true, err
	}
	text := string(page)
	title := "YouTube " + id
	if m := reTitle.FindStringSubmatch(text); m != nil {
		if t := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(html.UnescapeString(m[1])), "- YouTube")); t != "" {
			title = t
		}
	}
	tr := ytPickTrack(ytTracksFromPage(text))
	if tr == nil {
		return "", nil, true, errors.New("this video has no captions Outpost can read (YouTube may also have changed its page)")
	}
	cu, perr := url.Parse(tr.BaseURL)
	if perr != nil || cu.Scheme != "https" && !strings.HasPrefix(ytWatchBase, "http://") || !ytHostOK(cu.Hostname()) {
		return "", nil, true, errors.New("YouTube listed captions at an address Outpost does not follow")
	}
	q := cu.Query()
	q.Set("fmt", "json3")
	cu.RawQuery = q.Encode()
	raw, err := ytGet(ctx, cl, cu.String(), 4<<20)
	if err != nil {
		return "", nil, true, err
	}
	body, err := ytFormatCaptions(raw)
	if err != nil {
		return "", nil, true, err
	}
	if body == "" {
		return "", nil, true, errors.New("the captions were empty: paste the transcript instead")
	}
	kind := "captions"
	if tr.Kind == "asr" {
		kind = "automatic captions, may contain mistakes"
	}
	doc := title + "\nhttps://www.youtube.com/watch?v=" + id + "\nTranscript (" + kind + ", language " + tr.Lang + ")\n\n" + body
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < 32 {
			return '-'
		}
		return r
	}, title)
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	return strings.TrimSpace(name) + " (transcript).txt", []byte(doc), true, nil
}
