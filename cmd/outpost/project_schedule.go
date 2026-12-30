package main

// Schedules asked for in words. A project chat answers "check the dependencies every Monday" with a [schedule task]
// block; Outpost reads the times itself and puts a card under the answer with the request and the times. Nothing is saved
// until the owner clicks Save schedule in the web UI (the route takes no API token), which saves an ordinary saved task
// with a schedule (templates.go): it plans and runs on the owner's nodes, never on a paid model.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxScheduleCards  = 3
	scheduleBodyHint  = "The complete request for the planner, as it should be done each time."
	scheduleTitleHint = "A short name"
)

// ScheduleCard is a schedule an answer proposes, until the owner saves it or puts it away.
type ScheduleCard struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Prompt   string    `json:"prompt"`
	Schedule Schedule  `json:"schedule"`
	When     string    `json:"when"`              // Outpost's words for Schedule
	Note     string    `json:"note,omitempty"`    // what Outpost filled in
	Outside  bool      `json:"outside,omitempty"` // the answer that wrote it had read outside text
	OwnURLs  []string  `json:"own_urls,omitempty"`
	Saved    string    `json:"saved,omitempty"`  // the saved task it became
	Paused   bool      `json:"paused,omitempty"` // it was there already, and is paused
	Next     time.Time `json:"next,omitzero"`    // its first run
}

var scheduleBlockRe = newActionBlock("schedule task", true)

// scheduleGuidance is told to the model of a project conversation.
const scheduleGuidance = `
For work that should repeat (every day, every Monday, monthly), do not start a task: write this block. Outpost shows the owner a card, and saves it only when they click Save schedule there, so say that you put up a card, not that it is scheduled.

[schedule task]
When: every Monday at 09:00
Title: ` + scheduleTitleHint + `
` + scheduleBodyHint + `
[/schedule task]

When is plain words: every day, weekdays, every Monday and Thursday, every 6 hours or monthly on the 1st, and a time. Never cron. Scheduled runs plan and run on the owner's nodes. Changing or removing a schedule is done on the Scheduled page.
`

var (
	whenLineRe = regexp.MustCompile(`(?im)^[ \t]*(?:\*\*)?when(?:\*\*)?[ \t]*:(?:\*\*)?[ \t]*(.*)$`)
	nameLineRe = regexp.MustCompile(`(?im)^[ \t]*(?:\*\*)?title(?:\*\*)?[ \t]*:(?:\*\*)?[ \t]*(.*)$`)
	// scheduledSaidRe is an answer saying that something is scheduled.
	scheduledSaidRe = regexp.MustCompile(`(?i)\b(?:I(?:['’]ve| have|['’]ll| will)?\s+(?:now\s+)?(?:scheduled|set\s+(?:it|this|that)\s+up\s+to\s+run)|(?:it|this|that)\s+is\s+now\s+scheduled)\b`)
	// nowRe is the owner asking for a run at once as well.
	nowRe = regexp.MustCompile(`(?i)\b(?:right now|right away|immediately|straight away|now too|now as well|once now|(?:and|also)\b[^.!?]{0,30}\b(?:now|today))\b`)
)

const repeatUnit = `(?:hours?|days?|weeks?|months?|mornings?|evenings?|nights?|weekdays?|weekends?|(?:mon|tues|wednes|thurs|fri|satur|sun)days?)`

// A request to repeat something: the repetition opens the message, closes it or carries a time. A mention in passing
// ("the function that runs every hour") is not one.
var (
	recurOpenRe = regexp.MustCompile(`(?i)^\W*(?:(?:hi|ok|okay|also|and|now|please|can you|could you)\b[\s,]*)*(?:(?:every|each)\s+(?:\d+\s+|other\s+)?` + repeatUnit + `|schedule\b|(?:daily|weekly|monthly|nightly|hourly)\s*[,:])`)
	recurMidRe  = regexp.MustCompile(`(?i)(?:\b(?:every|each)\s+(?:\d+\s+|other\s+)?` + repeatUnit + `|\bon\s+(?:mon|tues|wednes|thurs|fri|satur|sun)days|\b(?:daily|weekly|monthly|nightly|hourly))(?:(?:\s+(?:morning|evening|night))?\s+at\s+(?:\d|noon|midnight)|(?:\s+(?:morning|evening|night|and\s+` + repeatUnit + `|on\s+\w+days?))*\s*[.!?]*\s*$)`)
	describesRe = regexp.MustCompile(`(?i)\b(?:that|which|it|this)\s+(?:runs?|ran|happens?|is run)\s*$`)
)

func recurringAsk(msg string) bool {
	if recurOpenRe.MatchString(msg) {
		return true
	}
	at := recurMidRe.FindStringIndex(msg)
	return at != nil && !describesRe.MatchString(msg[:at[0]])
}

const scheduledNothingNote = "**Nothing was scheduled.** No schedule card was made from this answer. Ask again with the times, or set it up on the Scheduled page."

// scheduleReminder goes at the end of what the model reads when the owner asked for something that repeats.
func scheduleReminder(msg string) string {
	if !recurringAsk(msg) {
		return ""
	}
	return "\nIf the owner wants work done on a repeating schedule, answer with one line and a [schedule task] block as in your rules, not a task or a thread. If they only talk about something that repeats, ignore this.\n"
}

var (
	clockRe    = regexp.MustCompile(`\b(?:at )?(\d{1,2})(?:[:.h](\d{2}))? ?([ap])\.?m\.?(?:\b|$| )|\b(?:at )?(\d{1,2}):(\d{2})\b|\bat (\d{1,2})\b|\b(?:at )?(noon|midday|midnight)\b`)
	hoursRe    = regexp.MustCompile(`\b(?:every|each) (\d{1,2}) ?(?:hours?|h)\b|\b(?:every|each) hour\b|\bhourly\b`)
	ordinalRe  = regexp.MustCompile(`\b(?:day (\d{1,2})|(\d{1,2}) ?(?:st|nd|rd|th))\b`)
	monthlyRe  = regexp.MustCompile(`\b(?:monthly|(?:every|each) month|of (?:the|every|each) month)\b`)
	weeklyRe   = regexp.MustCompile(`\b(?:weekly|(?:every|each) week)\b`)
	dailyRe    = regexp.MustCompile(`\b(?:daily|(?:every|each) day)\b`)
	nightlyRe  = regexp.MustCompile(`\b(?:nightly|(?:every|each) night)\b`)
	partRe     = regexp.MustCompile(`\b(morning|afternoon|evening|night)s?\b`)
	weekdaysRe = regexp.MustCompile(`\b(?:week ?days?|work ?days?|monday (?:to|through|-) ?friday)\b`)
	weekendRe  = regexp.MustCompile(`\bweekends?\b`)
	dayNameRe  = regexp.MustCompile(`\b(sun|mon|tue|tues|wed|thu|thur|thurs|fri|sat)(?:day|sday|nesday|rsday|urday)?s?\b`)
)

var whenFiller = routeWordSet("at on the of every each day days from starting a in and controller time local every-day")

// parseWhen reads the times of a schedule written in plain words. It takes only what it can read in full: a schedule that
// would run at other times than asked for is worse than none. note says what was filled in.
func parseWhen(text string) (s Schedule, note string, err error) {
	bad := func() (Schedule, string, error) {
		return Schedule{}, "", fmt.Errorf("Outpost can run every 1, 2, 3, 4, 6, 8 or 12 hours, daily, on chosen weekdays, weekly or monthly, not %q", clip(oneLine(text), 80))
	}
	w := " " + strings.ToLower(oneLine(text)) + " "
	w = strings.NewReplacer(",", " ", "&", " and ", "(", " ", ")", " ", "*", " ", "`", " ").Replace(w)
	w = strings.TrimRight(w, " .!") + " "
	take := func(re *regexp.Regexp) [][]string {
		m := re.FindAllStringSubmatch(w, -1)
		w = re.ReplaceAllString(w, " ")
		return m
	}

	clock := take(clockRe)
	if len(clock) > 1 {
		return bad()
	}
	nightly := len(take(nightlyRe)) > 0
	part := ""
	for _, p := range take(partRe) {
		if part != "" && part != p[1] {
			return bad()
		}
		part = p[1]
	}
	if nightly && part != "" && part != "night" {
		return bad()
	}
	hh, mm, timed := 0, 0, len(clock) == 1
	if timed {
		m := clock[0]
		switch {
		case m[1] != "":
			hh, _ = strconv.Atoi(m[1])
			mm, _ = strconv.Atoi(m[2])
			if hh < 1 || hh > 12 {
				return bad()
			}
			hh %= 12
			if m[3] == "p" {
				hh += 12
			}
		case m[4] != "":
			hh, _ = strconv.Atoi(m[4])
			mm, _ = strconv.Atoi(m[5])
		case m[6] != "":
			hh, _ = strconv.Atoi(m[6])
		case m[7] == "midnight":
			hh = 0
		default:
			hh = 12
		}
		if m[1] == "" && m[7] == "" && hh == 12 && (part == "night" || part == "evening" || nightly) {
			return bad() // "12 at night" is midnight to some and noon on a 24-hour clock
		}
		if m[1] == "" && m[7] == "" && hh < 12 {
			if part == "afternoon" || part == "evening" || (part == "night" || nightly) && hh >= 6 {
				hh += 12
			}
		}
		if hh > 23 || mm > 59 {
			return bad()
		}
	}

	hours := take(hoursRe)
	monthDay := take(ordinalRe)
	monthly := len(take(monthlyRe)) > 0
	everyWeekday := len(take(weekdaysRe)) > 0 // before "every week": "every week day"
	weekly := len(take(weeklyRe)) > 0
	daily := len(take(dailyRe)) > 0 || nightly
	var days [7]bool
	if everyWeekday {
		for d := 1; d <= 5; d++ {
			days[d] = true
		}
	}
	if len(take(weekendRe)) > 0 {
		days[0], days[6] = true, true
	}
	for _, m := range take(dayNameRe) {
		days[slices.Index([]string{"su", "mo", "tu", "we", "th", "fr", "sa"}, m[1][:2])] = true
	}
	for _, f := range strings.Fields(w) {
		if !whenFiller[f] {
			return bad()
		}
	}
	var list []int
	for d, on := range days {
		if on {
			list = append(list, d)
		}
	}

	switch {
	case len(hours) > 0:
		if len(hours) > 1 || len(monthDay) > 0 || monthly || weekly || len(list) > 0 || part != "" || nightly {
			return bad()
		}
		n := 1
		if hours[0][1] != "" {
			n, _ = strconv.Atoi(hours[0][1])
		}
		s = Schedule{Every: "hours", Hours: n}
	case monthly || len(monthDay) > 0:
		// "on the 1st" alone does not say how often
		if !monthly || len(monthDay) > 1 || weekly || daily || len(list) > 0 {
			return bad()
		}
		s = Schedule{Every: "monthly", Day: 1}
		if len(monthDay) == 1 {
			s.Day, _ = strconv.Atoi(monthDay[0][1] + monthDay[0][2])
		} else {
			note = "No day was given, so the 1st."
		}
	case len(list) > 0:
		if daily {
			return bad()
		}
		switch len(list) {
		case 1:
			s = Schedule{Every: "weekly", Weekday: list[0]}
		case 7:
			s = Schedule{Every: "daily"}
		default:
			s = Schedule{Every: "days", Days: list}
		}
	case weekly:
		if daily {
			return bad()
		}
		s, note = Schedule{Every: "weekly", Weekday: 1}, "No day was given, so Monday."
	case daily || part != "" && strings.Contains(strings.ToLower(text), "every "+part):
		s = Schedule{Every: "daily"}
	default:
		return bad()
	}
	if !timed && s.Every != "hours" {
		hh = 9
		switch {
		case nightly:
			hh = 2
		case part == "afternoon":
			hh = 14
		case part == "evening":
			hh = 18
		case part == "night":
			hh = 22
		}
		note = strings.TrimSpace(note + fmt.Sprintf(" No time was given, so %02d:00.", hh))
	}
	s.At = fmt.Sprintf("%02d:%02d", hh, mm)
	if err := s.check(); err != nil {
		return bad()
	}
	return s, note, nil
}

// words says a checked schedule, as the card shows it.
func (s Schedule) words() string {
	name := func(d int) string { return time.Weekday(d).String() }
	switch s.Every {
	case "hours":
		out := "Every hour, day and night"
		if s.Hours > 1 {
			out = fmt.Sprintf("Every %d hours, day and night", s.Hours)
		}
		if s.At != "00:00" {
			out += ", starting at " + s.At
		}
		return out
	case "weekly":
		return "Every " + name(s.Weekday) + " at " + s.At
	case "days":
		if slices.Equal(s.Days, []int{1, 2, 3, 4, 5}) {
			return "Every weekday at " + s.At
		}
		var n []string
		for _, d := range s.Days {
			n = append(n, name(d))
		}
		return "Every " + strings.Join(n[:len(n)-1], ", ") + " and " + n[len(n)-1] + " at " + s.At
	case "monthly":
		d := fmt.Sprintf("Monthly on day %d at %s", s.Day, s.At)
		if s.Day > 28 {
			d += " (the last day in shorter months)"
		}
		return d
	}
	return "Every day at " + s.At
}

// bareAsk is a request without the Title and When lines a model puts above it, to compare two of them.
func bareAsk(s string) string {
	s = whenLineRe.ReplaceAllString(nameLineRe.ReplaceAllString(s, ""), "")
	return strings.TrimSpace(s)
}

// notAlsoNow takes out the work that a schedule block of the same answer asks for: started as well, it would run at once,
// unasked. left says that something was taken out.
func notAlsoNow(owner string, blocks, asks []string, threads []threadBlock) ([]string, []threadBlock, bool) {
	if len(blocks) == 0 || nowRe.MatchString(owner) {
		return asks, threads, false
	}
	same := func(x string) bool {
		return slices.ContainsFunc(blocks, func(b string) bool { return sameWords(bareAsk(x), bareAsk(b)) })
	}
	n := len(asks) + len(threads)
	asks = slices.DeleteFunc(asks, same)
	threads = slices.DeleteFunc(threads, func(t threadBlock) bool { return same(t.brief) })
	return asks, threads, len(asks)+len(threads) < n
}

// splitScheduleBlocks takes the [schedule task] blocks out of an answer.
func splitScheduleBlocks(text string) (string, []string) {
	var blocks []string
	for _, m := range scheduleBlockRe.FindAllStringSubmatch(text, -1) {
		if s := strings.TrimSpace(m[1]); s != "" {
			blocks = append(blocks, s)
		}
	}
	if len(blocks) == 0 {
		return text, nil
	}
	rest := strings.TrimSpace(scheduleBlockRe.ReplaceAllString(text, ""))
	return regexp.MustCompile(`\n{3,}`).ReplaceAllString(rest, "\n\n"), blocks
}

// scheduleCards reads the blocks of an answer. problem says why one made no card. A block that only holds the words of
// the example makes none, and says nothing.
func scheduleCards(blocks []string, known func(string) bool, outside bool) (cards []ScheduleCard, problem string) {
	for _, b := range blocks {
		when, title := "", ""
		if m := whenLineRe.FindStringSubmatch(b); m != nil {
			when = strings.TrimSpace(m[1])
			b = strings.Replace(b, m[0], "", 1)
		}
		if m := nameLineRe.FindStringSubmatch(b); m != nil {
			title = strings.Trim(strings.TrimSpace(m[1]), `"*`)
			b = strings.Replace(b, m[0], "", 1)
		}
		prompt := strings.TrimSpace(b)
		if prompt == "" || sameWords(prompt, scheduleBodyHint) {
			problem = "**Nothing was scheduled:** the answer had no request for it."
			continue
		}
		s, note, err := parseWhen(when)
		if err != nil {
			if when == "" {
				err = errors.New("the answer gave no times")
			}
			problem = "**Nothing was scheduled:** " + err.Error() + "."
			continue
		}
		if len(cards) >= maxScheduleCards {
			problem = fmt.Sprintf("**Only %d schedules fit one answer.** Ask for the others again.", maxScheduleCards)
			break
		}
		if title == "" || sameWords(title, scheduleTitleHint) {
			title = firstLine(prompt, 60)
		}
		card := ScheduleCard{ID: newID("sch"), Title: clip(oneLine(title), 80), Prompt: clip(prompt, maxChatMsgChars), Schedule: s, When: s.words(), Note: note, Outside: outside}
		if known != nil {
			for _, raw := range extractURLsMax(card.Prompt, 1000) {
				for _, f := range addressForms(raw) {
					if k := pageKey(f); known(k) {
						card.OwnURLs = append(card.OwnURLs, k)
					}
				}
			}
		}
		cards = append(cards, card)
	}
	return cards, problem
}

// schedulesSummary tells a later answer what became of the cards under an earlier one.
func schedulesSummary(cards []ScheduleCard) string {
	out := ""
	for _, s := range cards {
		state := "not saved yet: it waits for the owner's click"
		if s.Saved != "" {
			state = "saved by the owner"
		}
		out += fmt.Sprintf("\n[Schedule card %q, %s: %s]", s.Title, s.When, state)
	}
	return out
}

// addScheduled saves t, or returns the saved task of the same person that already does exactly this.
func (c *Controller) addScheduled(t *Template) (*Template, error) {
	c.mu.Lock()
	mine := 0
	for _, o := range c.templates {
		if !owns(t.Owner, o.Owner) {
			continue
		}
		mine++
		if o.Schedule != nil && o.Request.Project == t.Request.Project && o.Request.Prompt == t.Request.Prompt && o.Schedule.words() == t.Schedule.words() {
			c.mu.Unlock()
			return o, nil
		}
	}
	if mine >= maxTemplates {
		c.mu.Unlock()
		return nil, fmt.Errorf("at most %d saved tasks; delete one first", maxTemplates)
	}
	c.templates = append(c.templates, t)
	c.saveTemplatesLocked()
	c.mu.Unlock()
	c.templatesSavedNow()
	return t, nil
}

// handleScheduleCard answers a card: {"msg", "card", "act": "save"|"dismiss"}. Only a signed-in browser of the chat's
// owner: a program with an API token never decides what runs on its own.
func (c *Controller) handleScheduleCard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Msg  string `json:"msg"`
		Card string `json:"card"`
		Act  string `json:"act"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil || (req.Act != "save" && req.Act != "dismiss") {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	me := c.me(r)
	ch := c.getChat(r.PathValue("id"))
	if ch == nil || !owns(me.ID, ch.Owner) {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	ch.mu.Lock()
	pid := ch.ProjectID
	var card ScheduleCard
	found := false
	if i := ch.msgIndex(req.Msg); i >= 0 {
		if k := slices.IndexFunc(ch.Messages[i].Schedules, func(s ScheduleCard) bool { return s.ID == req.Card }); k >= 0 {
			card, found = ch.Messages[i].Schedules[k], true
		}
	}
	ch.mu.Unlock()
	if !found {
		writeJSON(w, 404, map[string]string{"error": "that card is gone: reload the page"})
		return
	}
	if req.Act == "save" && card.Saved != "" && c.templateExists(card.Saved) {
		writeJSON(w, 200, map[string]any{"ok": true, "saved": card.Saved}) // an older tab: what was saved may have been edited since
		return
	}
	if req.Act == "save" {
		if pid == "" || !c.canUseProject(me, pid) {
			writeJSON(w, 404, map[string]string{"error": gone("project")})
			return
		}
		s := card.Schedule
		t := &Template{ID: newID("tpl"), Owner: me.ID, Name: card.Title, Created: time.Now(), ModelWrote: true, OwnURLs: card.OwnURLs,
			Request: createReq{Prompt: card.Prompt, Project: pid, Planner: "auto"}}
		if err := c.setSchedule(t, &s); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		saved, err := c.addScheduled(t)
		if err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		c.mu.Lock()
		card.Saved, card.Paused = saved.ID, saved.Paused != nil
		if saved.NextRun != nil {
			card.Next = *saved.NextRun
		}
		c.mu.Unlock()
	}
	ch.mu.Lock()
	if i := ch.msgIndex(req.Msg); i >= 0 {
		list := slices.Clone(ch.Messages[i].Schedules) // the old one may be in an answer being written out
		if k := slices.IndexFunc(list, func(s ScheduleCard) bool { return s.ID == req.Card }); k >= 0 {
			if req.Act == "dismiss" {
				list = slices.Delete(list, k, k+1)
			} else {
				list[k] = card
			}
		}
		ch.Messages[i].Schedules = list
	}
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]any{"ok": true, "saved": card.Saved})
}

// templateWritten: a chat model wrote the saved task's request; known accepts the addresses that are the person's.
func (c *Controller) templateWritten(id string) (bool, func(string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.templateLocked(id)
	if t == nil || !t.ModelWrote {
		return false, nil
	}
	own := slices.Clone(t.OwnURLs)
	return true, func(key string) bool { return slices.Contains(own, key) }
}

func (c *Controller) templateExists(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.templateLocked(id) != nil
}

// markWrittenLocked keeps the "a model wrote this" mark across a copy: a new saved task with the request of a marked one of
// the same person is that request. c.mu is held.
func (c *Controller) markWrittenLocked(t *Template) {
	for _, o := range c.templates {
		if o.ModelWrote && owns(t.Owner, o.Owner) && sameWords(o.Request.Prompt, t.Request.Prompt) {
			t.ModelWrote, t.OwnURLs = true, slices.Clone(o.OwnURLs)
			return
		}
	}
}

// addedURLs are the addresses in after that before did not have: the person typed those.
func addedURLs(before, after string) (out []string) {
	had := map[string]bool{}
	for _, raw := range extractURLsMax(before, 1000) {
		for _, f := range addressForms(raw) {
			had[pageKey(f)] = true
		}
	}
	for _, raw := range extractURLsMax(after, 1000) {
		for _, f := range addressForms(raw) {
			if k := pageKey(f); !had[k] {
				out = append(out, k)
			}
		}
	}
	return out
}
