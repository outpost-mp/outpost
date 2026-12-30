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
	"strconv"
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

// byHand reports whether a request is a person at the web UI: a signed-in session, not a token, a
// script, a connected program or a messaging app. Only such a message can skip a card.
func (c *Controller) byHand(r *http.Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k, found := c.liveSessionLocked(r)
	return found && c.sessionUserLocked(k) != nil
}

// markByHand marks the message a request adds when a person at the web UI sent it.
func (c *Controller) markByHand(r *http.Request) func(*ChatMsg) {
	ours := c.byHand(r)
	return func(m *ChatMsg) { m.ByHand = ours }
}

// markPicked is markByHand for a click on a question card's choice: a model wrote those words, so they never stand for
// the person's own order as typed words do. What a click allows is looked up by Outpost instead (project_click.go).
// An address in such a choice is not the person's.
func (c *Controller) markPicked(r *http.Request, picked bool) func(*ChatMsg) {
	if !picked {
		return c.markByHand(r)
	}
	return func(m *ChatMsg) {
		m.ByHand = false
		for k := range urlKeysIn(m.Text) {
			m.NotOwnURLs = append(m.NotOwnURLs, k)
		}
		slices.Sort(m.NotOwnURLs)
	}
}

// askedMessage is the message this answer is to, as it was when the answer began.
type askedMessage struct {
	id, text string
	ours     bool     // typed by a person at the web UI
	order    []AskAct // what the choice they clicked allows (project_click.go)
}

func (c *Controller) askedMessage(chatID string) askedMessage {
	ch := c.getChat(chatID)
	if ch == nil {
		return askedMessage{}
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		if m := ch.Messages[i]; m.Role == "user" {
			return askedMessage{id: m.ID, text: m.Text, ours: m.ByHand && !m.Picked && !m.notWritten(), order: m.Order}
		}
	}
	return askedMessage{}
}

// doneFor are the merges and starts already made on a message, with or without a card. They are kept
// on the message, so that asking for its answer again does not repeat one without a card.
func (c *Controller) doneFor(chatID, msgID string) []string {
	ch := c.getChat(chatID)
	if ch == nil {
		return nil
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if i := ch.msgIndex(msgID); i >= 0 {
		return slices.Clone(ch.Messages[i].Done)
	}
	return nil
}

func (c *Controller) markDone(chatID, msgID string, what ...string) {
	ch := c.getChat(chatID)
	if ch == nil {
		return
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if i := ch.msgIndex(msgID); i >= 0 {
		ch.Messages[i].Done = append(ch.Messages[i].Done, what...)
		ch.saveLocked()
	}
}

// A card is skipped only when the whole message is an order of one of these shapes. Anything else,
// a second sentence, a second line, a quote or a condition, shows the card.
const politeWords = `(?:(?:please|pls|ok|okay|yes|now|then|also|go ahead and|can you|could you|if (?:it is|it's|it’s) green)[ ,]+)*`

var (
	mergeOrderRe = regexp.MustCompile(`(?i)^` + politeWords + `merge (it|this|(?:the )?(?:pr|pull request)|(?:(?:the )?(?:prs?|pull requests?) )?#?\d+(?:(?:, ?|,? and )#?\d+)*)(?: into ([\w./-]*[\w/-]))?(?:[ ,]+(?:please|now))?[.!]?$`)
	startOrderRe = regexp.MustCompile(`(?i)^` + politeWords + `(?:run|start|trigger|launch|rerun|re-run|restart|kick off) ([^\n:;?!"'` + "`" + `]+?)[.!]?$`)
	numberRe     = regexp.MustCompile(`\d+`)
)

func orderText(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxAskingText || strings.ContainsAny(text, "\n\r") {
		return ""
	}
	return text
}

// mergeOrdered reports whether text orders the merge of pull request n into base. it is true when the
// message names no number: then the caller has to know which one is meant.
func mergeOrdered(text string, n int, base string) (ok, it bool) {
	m := mergeOrderRe.FindStringSubmatch(orderText(text))
	if m == nil || m[2] != "" && m[2] != base {
		return false, false
	}
	nums := numberRe.FindAllString(m[1], -1)
	if len(nums) == 0 {
		return true, true
	}
	return slices.Contains(nums, strconv.Itoa(n)), false
}

// startOrdered reports whether text orders this run and says nothing that the run does not: every word
// is the workflow's name, one of its inputs, the branch (after "on" or "branch") or a filler word.
// The workflow and every input value must be there. A branch other than the base must be named.
func startOrdered(text, server, workflow, branch, base string, inputs map[string]string) bool {
	m := startOrderRe.FindStringSubmatch(orderText(text))
	if m == nil {
		return false
	}
	stem := strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(workflow, ".yml"), ".yaml"))
	names := []string{strings.ToLower(workflow), stem, strings.TrimSuffix(stem, "s")}
	filler := []string{"the", "a", "workflow", "check", "checks", "stage", "again", "please", "now", "with", "and", "gitea", "forgejo", "github", "server", strings.ToLower(server)}
	words := strings.FieldsFunc(m[1], func(r rune) bool { return r == ' ' || r == ',' || r == '=' })
	named, onBranch := false, false
	said := map[string]bool{}
	for i := 0; i < len(words); i++ {
		w := strings.ToLower(words[i])
		switch {
		case (w == "on" || w == "branch") && i+1 < len(words) && words[i+1] == branch:
			onBranch = true
			i++
		case (w == "on" || w == "branch") && i+2 < len(words) && strings.EqualFold(words[i+1], "branch") && words[i+2] == branch:
			onBranch = true
			i += 2
		case slices.Contains(names, w):
			named = true
		default:
			known := slices.Contains(filler, w)
			for k, v := range inputs {
				if w == strings.ToLower(v) || v == "true" && w == strings.ToLower(k) {
					said[k], known = true, true
				} else if w == strings.ToLower(k) {
					known = true
				}
			}
			if !known {
				return false
			}
		}
	}
	return named && len(said) == len(inputs) && (onBranch || branch == base)
}
