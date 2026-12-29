package main

// "Always allow" for the two project chat actions that otherwise ask on every card: merging a pull
// request and starting a workflow (projects_pr_chat.go, projects_workflow_chat.go). A grant is one
// project's and narrow: merging into one branch of one repository, or one workflow file as it is, with
// exactly these inputs. It skips the card only when the person's own typed words ask for the action, so
// that text in a pull request, a log or a file cannot use it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type alwaysGrant struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	By    string `json:"by"` // the owner who chose it: another owner starts with none
	Added int64  `json:"added"`
}

const (
	maxAlwaysGrants = 100
	maxAskingText   = 300 // a longer message is more than a plain request, and may hold pasted text
)

var alwaysMu sync.Mutex

func alwaysFile(p *Project) string { return filepath.Join(p.dir, "always.json") }

// grantID names what a grant covers: any part that changes makes another grant.
func grantID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// grants are the project's grants by its present owner.
func grants(p *Project) []alwaysGrant {
	alwaysMu.Lock()
	defer alwaysMu.Unlock()
	return grantsLocked(p)
}

func grantsLocked(p *Project) []alwaysGrant {
	var all []alwaysGrant
	b, err := os.ReadFile(alwaysFile(p))
	if err != nil || json.Unmarshal(b, &all) != nil {
		return nil
	}
	p.mu.Lock()
	owner := p.Owner
	p.mu.Unlock()
	return slices.DeleteFunc(all, func(g alwaysGrant) bool { return !owns(g.By, owner) })
}

func granted(p *Project, id string) bool {
	return slices.ContainsFunc(grants(p), func(g alwaysGrant) bool { return g.ID == id })
}

func saveGrantsLocked(p *Project, all []alwaysGrant) error {
	if len(all) == 0 {
		if err := os.Remove(alwaysFile(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return writeFileAtomic(alwaysFile(p), b, 0o600)
}

// addGrant remembers one "Always allow"; the oldest go when there are too many.
func (c *Controller) addGrant(p *Project, uid, id, label string) error {
	alwaysMu.Lock()
	all := slices.DeleteFunc(grantsLocked(p), func(g alwaysGrant) bool { return g.ID == id })
	all = append(all, alwaysGrant{ID: id, Label: label, By: ownerID(uid), Added: time.Now().Unix()})
	if len(all) > maxAlwaysGrants {
		all = all[len(all)-maxAlwaysGrants:]
	}
	err := saveGrantsLocked(p, all)
	alwaysMu.Unlock()
	if u := c.currentUser(ownerID(uid)); u != nil && err == nil {
		c.auditAs(u.ID, u.Name, "", "project.always_allow", clipText(p.ID+" "+label, 400))
	}
	return err
}

// handleAlways lists the project's grants, and removes one (owner only).
func (c *Controller) handleAlways(w http.ResponseWriter, r *http.Request) {
	u := c.me(r)
	p := c.getProject(r.PathValue("id"))
	if p == nil || !owns(u.ID, p.Owner) {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
		return
	}
	if gid := r.PathValue("grant"); r.Method == http.MethodDelete {
		alwaysMu.Lock()
		err := saveGrantsLocked(p, slices.DeleteFunc(grantsLocked(p), func(g alwaysGrant) bool { return g.ID == gid }))
		alwaysMu.Unlock()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": explainErr(err)})
			return
		}
		c.auditAs(u.ID, u.Name, "", "project.always_allow_removed", p.ID+" "+clip(gid, 40))
	}
	out := grants(p)
	if out == nil {
		out = []alwaysGrant{}
	}
	writeJSON(w, 200, map[string]any{"grants": out})
}

// typedText is the newest message of the chat when a person typed it, else "".
func (c *Controller) typedText(chatID string) string {
	ch := c.getChat(chatID)
	if ch == nil {
		return ""
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		if m := ch.Messages[i]; m.Role == "user" {
			if m.notWritten() {
				return ""
			}
			return m.Text
		}
	}
	return ""
}

const askLead = `(?:^|[.!?;,:\n]\s*|\b(?:and|then)\s+)(?:(?:please|pls|ok|okay|yes|now|just|also|go ahead and|can you|could you|will you|would you)[\s,]+)*`

var (
	askMergeRe = regexp.MustCompile(`(?i)` + askLead + `merge\b`)
	askStartRe = regexp.MustCompile(`(?i)` + askLead + `(?:run|start|trigger|launch|rerun|re-run|restart|kick off)\b`)
	negationRe = regexp.MustCompile(`(?i)\b(?:no|not|never|don['’]?t|doesn['’]?t|without|wait|stop)\b`)
	numberRe   = regexp.MustCompile(`\d+`)
)

// plainRequest reports whether text is a short request that uses the verb as an order.
func plainRequest(text string, verb *regexp.Regexp) bool {
	return utf8.RuneCountInString(text) <= maxAskingText && verb.MatchString(text) && !negationRe.MatchString(text)
}

// hasWord reports whether word stands by itself in text, in any case.
func hasWord(text, word string) bool {
	if word == "" {
		return false
	}
	re, err := regexp.Compile(`(?i)(?:^|[^\w./-])` + regexp.QuoteMeta(word) + `(?:$|[^\w/-])`)
	return err == nil && re.MatchString(text)
}
