package transfer

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"
)

// Link test: how fast and how far away another node's peer server is. The server answers
// GET /v1/speed?bytes=N with N bytes of zeros (N capped at MaxSpeedBytes) behind the same
// granted token as file downloads; the client times a few empty requests on one connection
// (round trip) and then one bulk download (throughput). Nothing is stored on either side.

// MaxSpeedBytes is the most a speed request may ask the server to send.
const MaxSpeedBytes = 256 << 20

var zeros = make([]byte, 64<<10)

func (s *Server) speedHandler(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var n int64
	if _, err := fmt.Sscanf(r.URL.Query().Get("bytes"), "%d", &n); err != nil || n < 0 || n > MaxSpeedBytes {
		http.Error(w, "bytes must be between 0 and 256 MiB", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(n))
	w.Header().Set("Cache-Control", "no-store")
	for n > 0 {
		k := int64(len(zeros))
		if n < k {
			k = n
		}
		if _, err := w.Write(zeros[:k]); err != nil {
			return
		}
		n -= k
	}
}

// LinkResult is what a link test measured.
type LinkResult struct {
	RTTMs float64 `json:"rtt_ms"` // median round trip of an empty request on a warm connection
	Mbps  float64 `json:"mbps"`   // megabits per second of the bulk download
}

// MeasureLink tests the link to the peer server at addr (host:port) pinned to fp, with the
// granted token. bytes is the bulk download size (at least 1 MiB).
func MeasureLink(ctx context.Context, addr, fp, token string, bytes int64) (LinkResult, error) {
	if bytes < 1<<20 || bytes > MaxSpeedBytes {
		return LinkResult{}, errors.New("link test size out of range")
	}
	tr := &http.Transport{TLSClientConfig: PinTLS(fp), ForceAttemptHTTP2: false, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}, DisableCompression: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: noRedirect}
	get := func(n int64) (time.Duration, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://%s/v1/speed?bytes=%d", addr, n), nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return 0, fmt.Errorf("the node answered HTTP %d", resp.StatusCode)
		}
		got, err := io.Copy(io.Discard, resp.Body)
		if err != nil {
			return 0, err
		}
		if got != n {
			return 0, fmt.Errorf("got %d of %d bytes", got, n)
		}
		return time.Since(start), nil
	}
	if _, err := get(0); err != nil { // connects and warms the connection; not counted
		return LinkResult{}, err
	}
	var rtts []float64
	for i := 0; i < 5; i++ {
		d, err := get(0)
		if err != nil {
			return LinkResult{}, err
		}
		rtts = append(rtts, float64(d.Microseconds())/1000)
	}
	sort.Float64s(rtts)
	d, err := get(bytes)
	if err != nil {
		return LinkResult{}, err
	}
	secs := d.Seconds()
	if secs <= 0 {
		secs = 1e-6
	}
	return LinkResult{RTTMs: rtts[len(rtts)/2], Mbps: float64(bytes) * 8 / 1e6 / secs}, nil
}
