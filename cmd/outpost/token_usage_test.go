package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestUsagePerToken(t *testing.T) {
	c, m, _, _ := compatMux(t)
	c.dataDir = t.TempDir()
	c.users = []*User{{ID: adminID, Name: "Ann", Role: roleAdmin}, {ID: "bob", Name: "Bob", Role: roleUser}}
	c.apiTokens = []apiToken{{ID: "a", Name: "Editor", Hash: hashAPIToken("tok"), Scope: "chat"},
		{ID: "b", Name: "Bob's script", Hash: hashAPIToken("bob"), Scope: "chat", Owner: "bob"}, {ID: "c", Name: "Idle", Hash: hashAPIToken("idle")}}
	month := monthKey(time.Now())
	for _, path := range []string{"/v1/messages", "/ollama/api/chat"} {
		body := `{"model":"auto","max_tokens":20,"stream":false,"messages":[{"role":"user","content":"hi"}]}`
		if rec := send(m, "POST", path, body, tokHdr); rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	bob := map[string]string{"Authorization": "Bearer bob"}
	send(m, "POST", "/v1/messages", `{"model":"auto","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`, bob)
	rows, since := c.tokenUseFor(month, "")
	total := c.localUsage().month(month, 31)
	if len(rows) != 2 || rows[0].ID != "a" || rows[0].Calls != 2 || rows[0].Name != "Editor" || rows[0].OwnerName != "Ann" || rows[0].Revoked || since != "" {
		t.Fatalf("%+v, since %q", rows, since)
	}
	if rows[0].In+rows[1].In != total.In || rows[0].Out+rows[1].Out != total.Out || rows[0].Calls+rows[1].Calls != total.Calls || total.Out == 0 {
		t.Errorf("rows %+v do not add up to %+v", rows, total)
	}
	// A person sees only their own tokens.
	if rows, _ := c.tokenUseFor(month, "bob"); len(rows) != 1 || rows[0].ID != "b" {
		t.Errorf("Bob sees %+v", rows)
	}
	// Revoked: the row stays. Account deleted: the name goes, also from the disk.
	c.apiTokens = c.apiTokens[:1]
	if rows, _ := c.tokenUseFor(month, "bob"); len(rows) != 1 || !rows[0].Revoked || rows[0].Name != "Bob's script" {
		t.Errorf("revoked: %+v", rows)
	}
	c.localUsage().forgetTokenOwner("bob")
	rows, _ = c.tokenUseFor(month, "")
	if len(rows) != 2 || rows[1].Name != "" || rows[1].Owner != "" || rows[1].Calls != 1 {
		t.Errorf("after the account was deleted: %+v", rows)
	}
	b, err := os.ReadFile(c.localUsage().path)
	if err != nil || strings.Contains(string(b), "script") || !strings.Contains(string(b), "Editor") {
		t.Errorf("on disk: %v %s", err, b)
	}
}

// The last request of a token whose account was deleted meanwhile is counted, without bringing its name back.
func TestTokenUseAfterAccountDeleted(t *testing.T) {
	c := &Controller{}
	r, _ := http.NewRequest("GET", "/", nil)
	withToken(r, apiToken{ID: "gone", Name: "secret name", Owner: "deleted"})
	c.recordTokenUse(r.Context(), tokenUse{Embeds: 1, EmbedIn: 9})
	c.recordTokenUse(r.Context(), tokenUse{Pictures: 2})
	r, _ = http.NewRequest("GET", "/", nil)
	c.recordTokenUse(r.Context(), tokenUse{Calls: 1}) // a browser session
	rows, _ := c.tokenUseFor(monthKey(time.Now()), "")
	if len(rows) != 1 || rows[0].tokenUse != (tokenUse{Embeds: 1, EmbedIn: 9, Pictures: 2}) || !rows[0].Revoked {
		t.Fatalf("%+v", rows)
	}
	if got := rows[0].line(); got != "token a deleted account's token: 0 calls, 0 tokens in, 0 out, 1 embedding calls (9 tokens), 2 pictures" {
		t.Error(got)
	}
}

// A ledger from before the counts per token says since when there are any; old months are dropped; a future month moves to now.
func TestTokenUseMonths(t *testing.T) {
	now := time.Now()
	c := &Controller{dataDir: t.TempDir()}
	old, _ := json.Marshal(map[string]any{"days": map[string]any{now.Format(time.DateOnly): localDay{Calls: 3}}})
	if err := os.WriteFile(c.dataDir+"/local-usage.json", old, 0o600); err != nil {
		t.Fatal(err)
	}
	month := monthKey(now)
	if _, since := c.tokenUseFor(month, ""); since != now.Format(time.DateOnly) {
		t.Errorf("since %q", since)
	}
	if _, since := c.tokenUseFor("2020-01", ""); since != "" {
		t.Errorf("another month: since %q", since)
	}
	l := c.localUsage()
	l.mu.Lock()
	l.tokenLocked("2020-01", "a", &tokenUse{Calls: 1})
	l.tokenLocked(month, "a", &tokenUse{Calls: 1, Name: "x", Owner: adminID})
	l.tokenLocked(monthKey(now.AddDate(3, 0, 0)), "a", &tokenUse{Calls: 5})
	l.mu.Unlock()
	l.tidyFuture(now)
	l.flush()
	c2 := &Controller{dataDir: c.dataDir, users: []*User{{ID: adminID}}}
	if rows, since := c2.tokenUseFor(month, ""); len(rows) != 1 || rows[0].Calls != 6 || rows[0].Name != "x" || since == "" {
		t.Errorf("%+v, since %q", rows, since)
	}
	if n := len(c2.localUsage().Tokens); n != 1 {
		t.Errorf("%d months kept", n)
	}
	// A new install that saw no token yet is not an old ledger after a restart.
	c3 := &Controller{dataDir: t.TempDir()}
	c3.recordLocal(&InferenceOutput{OutputTokens: 5})
	c3.localUsage().flush()
	if _, since := (&Controller{dataDir: c3.dataDir}).tokenUseFor(month, ""); since != "" {
		t.Errorf("a new install: since %q", since)
	}
}

// One call after a quiet time is saved for its token as well, not only in the total: a crash right after loses neither.
func TestTokenUseSavedWithTheTotal(t *testing.T) {
	c, m, _, _ := compatMux(t)
	c.dataDir = t.TempDir()
	if rec := send(m, "POST", "/v1/messages", `{"model":"auto","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`, tokHdr); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	c2 := &Controller{dataDir: c.dataDir}
	month := monthKey(time.Now())
	if rows, _ := c2.tokenUseFor(month, ""); len(rows) != 1 || rows[0].Calls != 1 || c2.localUsage().month(month, 31).Calls != 1 {
		t.Errorf("on disk: %+v, total %+v", rows, c2.localUsage().month(month, 31))
	}
}
