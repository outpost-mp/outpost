package transfer

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMeasureLink(t *testing.T) {
	p := newPeer(t, "a", "/nonexistent", "tok")
	res, err := MeasureLink(context.Background(), p.Addr, p.Fingerprint, "tok", 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mbps <= 0 || res.RTTMs < 0 || res.RTTMs > 1000 {
		t.Fatalf("%+v", res)
	}
}

func TestMeasureLinkRefusals(t *testing.T) {
	p := newPeer(t, "a", "/nonexistent", "tok")
	if _, err := MeasureLink(context.Background(), p.Addr, p.Fingerprint, "wrong", 2<<20); err == nil {
		t.Fatal("a token that was not granted must be refused")
	}
	if _, err := MeasureLink(context.Background(), p.Addr, strings.Repeat("0", 64), "tok", 2<<20); err == nil {
		t.Fatal("a certificate that does not match the pin must be refused")
	}
	if _, err := MeasureLink(context.Background(), p.Addr, p.Fingerprint, "tok", MaxSpeedBytes+1); err == nil {
		t.Fatal("too big a test")
	}
	p.srv.Grant("short", 50*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	if _, err := MeasureLink(context.Background(), p.Addr, p.Fingerprint, "short", 2<<20); err == nil {
		t.Fatal("an expired token must be refused")
	}
}

func TestSpeedHandlerBounds(t *testing.T) {
	p := newPeer(t, "a", "/nonexistent", "tok")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: PinTLS(p.Fingerprint)}}
	for q, want := range map[string]int{"bytes=0": 200, "bytes=1024": 200, "bytes=-1": 400, "bytes=x": 400, "": 400, "bytes=268435457": 400} {
		req, _ := http.NewRequest("GET", "https://"+p.Addr+"/v1/speed?"+q, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%q: HTTP %d, want %d", q, resp.StatusCode, want)
		}
	}
	req, _ := http.NewRequest("GET", "https://"+p.Addr+"/v1/speed?bytes=0", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("no token: HTTP %d", resp.StatusCode)
	}
}
