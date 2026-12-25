package main

// Usage per API token: how many answers, tokens, embeddings and pictures each token's apps got per month, for the Usage
// page. It lives in the local usage ledger (localusage.go) and holds counts and the token's name only, nothing of what
// was asked.
//
// Counted is what a request waits for itself: the outside APIs, and the MCP tool ask_local_model. A chat or task that an
// app starts goes on without the request that started it, so its calls count with everything else the cluster did.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// tokenUse is one token in one month.
type tokenUse struct {
	Name     string `json:"name,omitempty"`  // as it was at its last call: kept when the token is revoked, not when its owner's account is deleted
	Owner    string `json:"owner,omitempty"` // account id
	Calls    int    `json:"calls,omitempty"`
	In       int    `json:"in,omitempty"`
	Cached   int    `json:"cached,omitempty"` // of In: reused instead of read again
	Out      int    `json:"out,omitempty"`
	Embeds   int    `json:"embeds,omitempty"`   // embedding requests, which are not answers
	EmbedIn  int    `json:"embed_in,omitempty"` // and the tokens they read
	Pictures int    `json:"pictures,omitempty"`
}

func (u *tokenUse) add(o *tokenUse) {
	u.Calls, u.In, u.Cached, u.Out = u.Calls+o.Calls, u.In+o.In, u.Cached+o.Cached, u.Out+o.Out
	u.Embeds, u.EmbedIn, u.Pictures = u.Embeds+o.Embeds, u.EmbedIn+o.EmbedIn, u.Pictures+o.Pictures
}

type viaTokenKey struct{}

// withToken notes on a request which API token let it in. Every wrapper whose routes can use a model calls it.
func withToken(r *http.Request, t apiToken) {
	*r = *r.WithContext(context.WithValue(r.Context(), viaTokenKey{}, t))
}

// recordTokenUse adds use to the token that ctx's request came with, if any.
func (c *Controller) recordTokenUse(ctx context.Context, use tokenUse) {
	t, _ := ctx.Value(viaTokenKey{}).(apiToken)
	if t.ID == "" {
		return
	}
	c.mu.Lock()
	if owner := ownerID(t.Owner); c.userByIDLocked(owner) != nil { // else the account was deleted while this ran: no name comes back
		use.Name, use.Owner = t.Name, owner
	}
	c.mu.Unlock()
	now := time.Now()
	l := c.localUsage()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tokenLocked(monthKey(now), t.ID, &use)
	if use.Calls == 0 { // an answer is saved together with the total it is part of (recordLocal, right after this)
		l.saveSoonLocked(now)
	}
}

func (l *localUsage) tokenLocked(month, id string, use *tokenUse) {
	if l.Tokens == nil {
		l.Tokens = map[string]map[string]*tokenUse{}
	}
	if l.Tokens[month] == nil {
		l.Tokens[month] = map[string]*tokenUse{}
	}
	u := l.Tokens[month][id]
	if u == nil {
		u = &tokenUse{}
		l.Tokens[month][id] = u
	}
	u.add(use)
	if use.Owner != "" {
		u.Name, u.Owner = use.Name, use.Owner
	}
}

// forgetTokenOwner takes a deleted account's name for its tokens, and the account, out of the ledger. The counts stay.
func (l *localUsage) forgetTokenOwner(uid string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := false
	for _, m := range l.Tokens {
		for _, u := range m {
			if u != nil && u.Owner == uid {
				u.Name, u.Owner, changed = "", "", true
			}
		}
	}
	if changed && l.path != "" {
		l.saveLocked(time.Now())
	}
}

// tokenUseView is a row of the Usage page's table.
type tokenUseView struct {
	ID string `json:"id"`
	tokenUse
	OwnerName string `json:"owner_name,omitempty"`
	Revoked   bool   `json:"revoked,omitempty"`
}

// tokenUseFor lists the tokens used in a month, the most tokens first: all of them, or with uid one person's own. since
// is the day the counting began when that was during this month, "" otherwise.
func (c *Controller) tokenUseFor(month, uid string) (rows []tokenUseView, since string) {
	l := c.localUsage()
	l.mu.Lock()
	for id, u := range l.Tokens[month] {
		if u != nil && (uid == "" || u.Owner == uid) {
			rows = append(rows, tokenUseView{ID: id, tokenUse: *u})
		}
	}
	if strings.HasPrefix(l.TokensSince, month) {
		since = l.TokensSince
	}
	l.mu.Unlock()
	c.mu.Lock()
	live := map[string]bool{}
	for _, t := range c.apiTokens {
		live[t.ID] = true
	}
	for i := range rows {
		r := &rows[i]
		r.Revoked = !live[r.ID]
		if u := c.userByIDLocked(r.Owner); u != nil {
			r.OwnerName = u.Name
		}
	}
	c.mu.Unlock()
	slices.SortFunc(rows, func(a, b tokenUseView) int {
		if x, y := a.In+a.Out+a.EmbedIn, b.In+b.Out+b.EmbedIn; x != y {
			return y - x
		}
		return strings.Compare(a.ID, b.ID)
	})
	return rows, since
}

// line is the row as `outpost spending` prints it.
func (t *tokenUseView) line() string {
	name := firstNonEmpty(t.Name, "a deleted account's token")
	if t.Revoked && t.Name != "" {
		name += " (revoked)"
	}
	parts := []string{fmt.Sprintf("%d calls, %d tokens in, %d out", t.Calls, t.In, t.Out)}
	if t.Embeds > 0 {
		parts = append(parts, fmt.Sprintf("%d embedding calls (%d tokens)", t.Embeds, t.EmbedIn))
	}
	if t.Pictures > 0 {
		parts = append(parts, fmt.Sprintf("%d pictures", t.Pictures))
	}
	return "token " + cliClip(name, 40) + ": " + strings.Join(parts, ", ")
}
