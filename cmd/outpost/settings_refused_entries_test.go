package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// An entry that cannot be read used to be left out while the page said that it was saved.
func TestUnreadableProxiesAndOriginsAreRefused(t *testing.T) {
	c := settingsController(t)
	save := func(body string) (int, string) {
		w := httptest.NewRecorder()
		c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	for _, body := range []string{`{"trusted_proxies":"192.0.2.1, 192.0.2.0/24"}`, `{"api_cors_origins":["https://app.example.local/"," "]}`} {
		if code, out := save(body); code != 200 {
			t.Fatalf("%s: %d %s", body, code, out)
		}
	}
	before := string(liveSettings(t, c))
	many := `{"api_cors_origins":["` + strings.Repeat(`http://a.example.local","`, maxCORSOrigins) + `http://b.example.local"]}`
	for body, want := range map[string]string{
		`{"trusted_proxies":"lab test"}`:                       `lab`,
		`{"trusted_proxies":"192.0.2.1 192.0.2.0/99"}`:         `192.0.2.0/99`,
		`{"api_cors_origins":["lab"]}`:                         `lab`,
		`{"api_cors_origins":["https://"]}`:                    `https://`,
		`{"api_cors_origins":["https://app.example.local/a"]}`: `without a path`,
		many: `at most 20`,
	} {
		if code, out := save(body); code != 400 || !strings.Contains(out, want) {
			t.Errorf("%.60s: %d %s", body, code, out)
		}
	}
	if after := string(liveSettings(t, c)); after != before {
		t.Errorf("a refused save changed the settings: %s", after)
	}
	for _, body := range []string{`{"trusted_proxies":""}`, `{"api_cors_origins":[]}`} {
		if code, out := save(body); code != 200 {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
}
