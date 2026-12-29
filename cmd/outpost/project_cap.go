package main

// A project's own monthly spending cap, beside the controller's. What a project's paid calls cost is counted under the
// project in the spending ledger, so it stays counted when the task or chat that made them is deleted.

import (
	"strings"
	"time"
)

// spendProject is the project a paid call belongs to, "" for none. id is what the call is booked under: a project, a
// task or a chat, with or without the prefix that says what was done for it. Ask before the call: what is deleted
// while it runs is not found afterwards.
func (c *Controller) spendProject(id string) string {
	id, _, _ = strings.Cut(id, "@") // one person's entry (spendIDFor)
	ids := []string{id}
	for _, prefix := range []string{"projchat_", "projdraft_", "prreview_", "opinion_", "chat_"} {
		if rest, ok := strings.CutPrefix(id, prefix); ok {
			ids = append(ids, rest)
		}
	}
	for _, id := range ids {
		c.mu.Lock()
		p, t := c.projects[id], c.tasks[id]
		c.mu.Unlock()
		ch := c.getChat(id)
		switch {
		case p != nil:
			return p.ID
		case t != nil:
			t.mu.Lock()
			defer t.mu.Unlock()
			return t.ProjectID
		case ch != nil:
			ch.mu.Lock()
			defer ch.mu.Unlock()
			return ch.ProjectID
		}
	}
	return ""
}

// projectCap returns a project's monthly cap (0 = none of its own) and what it has cost this month.
func (c *Controller) projectCap(pid string) (limit, spent float64) {
	p := c.getProject(pid)
	if p == nil {
		return 0, 0
	}
	p.mu.Lock()
	limit = p.MonthlyCapUSD
	p.mu.Unlock()
	return limit, c.spendLedger().projectTotal(pid, time.Now())
}

// capFor is the monthly cap with the least room for a paid call booked under id: the controller's, or the one of the
// project it belongs to. name is what a refusal calls it. limit is 0 when neither applies.
func (c *Controller) capFor(id string) (limit, spent float64, name string) {
	limit, spent = c.monthlyCap()
	name = "monthly spending cap"
	if pl, ps := c.projectCap(c.spendProject(id)); pl > 0 && (limit <= 0 || pl-ps < limit-spent) {
		limit, spent, name = pl, ps, "project's monthly spending cap"
	}
	return limit, spent, name
}

func (l *spendLedger) projectTotal(pid string, at time.Time) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if m := l.Months[monthKey(at)]; m != nil {
		return m.Projects[pid]
	}
	return 0
}
