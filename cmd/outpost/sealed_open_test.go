package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// sealedTab is a browser tab on the app's page: it keeps the cookies it is given.
func sealedTab(h *sealedApp, uid string) func() *httptest.ResponseRecorder {
	name, value, _ := strings.Cut(signedIn(h.c, uid), "=")
	jar := map[string]string{name: value}
	return func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://ctl.example.local:8446/", nil)
		r.Header.Set("Accept", "text/html")
		for k, v := range jar {
			r.AddCookie(&http.Cookie{Name: k, Value: v})
		}
		w := httptest.NewRecorder()
		h.serveWeb(w, r)
		for _, k := range w.Result().Cookies() {
			if k.MaxAge < 0 {
				delete(jar, k.Name)
			} else {
				jar[k.Name] = k.Value
			}
		}
		return w
	}
}

// The page that says "Starting" reloads by itself. A copy that fails after its launch must then be shown as failed, not
// replaced by a new one with every reload.
func TestSealedWaitingPageShowsWhyTheStartFailed(t *testing.T) {
	sealedRuns(t)
	h, host := sealedFixture(t)
	host.broken = func([]string) bool { return true }
	visit := sealedTab(h, "u1")
	if w := visit(); w.Header().Get("Refresh") == "" {
		t.Fatalf("the first visit: %d %s", w.Code, w.Body)
	}
	if err := h.boxes["u1"].untilReady(); err == nil {
		t.Fatal("it got ready")
	}
	for range 2 { // the reload, and one more look
		w := visit()
		if len(host.starts) != 1 {
			break
		}
		if !strings.Contains(w.Body.String(), "it said so") || w.Header().Get("Refresh") != "" {
			t.Fatalf("the reload: %d %s", w.Code, w.Body)
		}
		return // the page stopped reloading: the next visit is by hand
	}
	t.Fatalf("the reload started it again: %v", host.starts)
}

// A visit by hand after that tries again at once.
func TestSealedVisitByHandTriesAgain(t *testing.T) {
	sealedRuns(t)
	h, host := sealedFixture(t)
	host.broken = func([]string) bool { return true }
	visit := sealedTab(h, "u1")
	visit()
	_ = h.boxes["u1"].untilReady()
	visit() // the reload that shows why
	host.broken = nil
	visit()
	if len(host.starts) != 2 {
		t.Fatalf("starts: %v", host.starts)
	}
}

// The loop may look while somebody's first visit is still starting their copy.
func TestSealedKeepLeavesACopyThatIsStartingForSomebody(t *testing.T) {
	sealedRuns(t)
	h, host := sealedFixture(t)
	looked := make(chan struct{})
	host.broken = func([]string) bool {
		go func() { h.keep(); close(looked) }()
		time.Sleep(200 * time.Millisecond) // keep has made up its mind and waits for its turn
		return false
	}
	sealedTab(h, "u1")()
	<-looked
	if !host.runs(h.kind.unit(h.st.Accounts["u1"].N)) {
		t.Fatal("the loop stopped the copy that was starting")
	}
}
