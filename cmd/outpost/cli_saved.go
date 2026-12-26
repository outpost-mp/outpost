package main

// `outpost saved list`, `saved run NAME [--wait]`, `task wait ID` and `task logs ID [--follow]`.
// A token with the "Run saved tasks" scope reaches only POST /api/templates/{id}/run and GET .../status, so `saved run`
// works with it too: it takes the argument as an ID when it cannot list, and waits on the status route.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"
)

type cliSaved struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Headless   bool       `json:"headless"`
	Schedule   *Schedule  `json:"schedule"`
	NextRun    *time.Time `json:"next_run"`
	LastRun    *time.Time `json:"last_run"`
	LastTask   string     `json:"last_task"`
	LastStatus string     `json:"last_status"`
	Paused     *time.Time `json:"paused"`
}

// findSaved matches a saved task by ID, by name (any case), or by a unique part of its name.
func findSaved(list []cliSaved, want string) (*cliSaved, error) {
	w := strings.ToLower(strings.TrimSpace(want))
	for i := range list {
		if list[i].ID == want {
			return &list[i], nil
		}
	}
	for i := range list {
		if strings.ToLower(list[i].Name) == w {
			return &list[i], nil
		}
	}
	var hits []*cliSaved
	for i := range list {
		if strings.Contains(strings.ToLower(list[i].Name), w) {
			hits = append(hits, &list[i])
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) == 0 {
		return nil, fmt.Errorf("no saved task called %q (see outpost saved list)", want)
	}
	var names []string
	for _, h := range hits {
		names = append(names, h.Name)
	}
	return nil, fmt.Errorf("%q matches more than one saved task: %s", want, strings.Join(names, "; "))
}

func cliSavedCmd(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || args[0] == "list" || args[0] == "ls" {
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			args = args[1:]
		}
		return cliSavedList(args, out, errOut)
	}
	if args[0] == "run" {
		return cliSavedRun(args[1:], out, errOut)
	}
	return cliUnknown("saved", args[0], errOut)
}

func cliSavedList(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("saved list", flag.ContinueOnError)
	_, c, code := cliStart("saved list", "[--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	var list []cliSaved
	raw, err := c.getJSON("/api/templates", &list)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(raw))
		return cliOK
	}
	sort.SliceStable(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	rows := [][]string{{"ID", "NAME", "HEADLESS", "NEXT RUN", "LAST RUN"}}
	for _, s := range list {
		next := "-"
		if s.Paused != nil {
			next = "paused"
		} else if s.NextRun != nil {
			next = s.NextRun.Local().Format("2006-01-02 15:04")
		}
		last := "-"
		if s.LastRun != nil {
			last = s.LastRun.Local().Format("2006-01-02 15:04") + " " + firstNonEmpty(s.LastStatus, "")
		}
		rows = append(rows, []string{s.ID, s.Name, map[bool]string{true: "yes", false: "no"}[s.Headless], next, strings.TrimSpace(last)})
	}
	cliTable(out, rows)
	if len(list) == 0 {
		fmt.Fprintln(errOut, "no saved tasks yet: save one from a task in the web UI")
	}
	return cliOK
}

func cliSavedRun(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("saved run", flag.ContinueOnError)
	wait := fs.Bool("wait", false, "wait for the run to finish")
	approve := fs.Bool("approve", false, "with --wait and a Full access token: approve the plan when it is ready (headless saved tasks approve their own)")
	timeout := fs.Duration("timeout", 2*time.Hour, "with --wait: stop waiting after this long")
	poll := fs.Duration("poll", 5*time.Second, "with --wait: how often to check")
	follow := fs.Bool("follow", false, "with --wait and a Full access token: also print the task's log lines (to stderr)")
	pos, c, code := cliStart("saved run", "NAME|ID [--wait] [--approve] [--timeout 2h]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	if (*approve || *follow) && !*wait { // not refused: a headless saved task approves its own plan
		fmt.Fprintln(errOut, "note: --approve and --follow do nothing without --wait")
	}
	id := pos[0]
	var list []cliSaved
	if _, err := c.getJSON("/api/templates", &list); err == nil {
		s, err := findSaved(list, pos[0])
		if err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return cliFailed
		}
		id = s.ID
	} else if !strings.HasPrefix(id, "tpl") {
		// A run-only token cannot list saved tasks; it must be given the ID (shown in the web UI and by saved list).
		fmt.Fprintln(errOut, "error:", explainErr(err))
		if cliErrCode(err) == cliConnError && !errors.As(err, new(cliNetErr)) {
			fmt.Fprintln(errOut, "a Run saved tasks token cannot look names up: pass the saved task's ID (it starts with tpl)")
		}
		return cliErrCode(err)
	}
	b, status, err := c.do("POST", "/api/templates/"+url.PathEscape(id)+"/run", strings.NewReader("{}"), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if status/100 != 2 {
		fmt.Fprintln(errOut, "error:", apiError(status, b))
		if status == 401 || status == 403 {
			return cliConnError
		}
		return cliFailed
	}
	var made struct{ ID string }
	_ = json.Unmarshal(b, &made)
	fmt.Fprintf(errOut, "task %s started\n", made.ID)
	if !*wait {
		if cc.asJSON {
			fmt.Fprintln(out, string(b))
		} else {
			fmt.Fprintln(out, made.ID)
		}
		return cliOK
	}
	// A Full access token can read the task itself, which tells more (questions, held plans, auto resume).
	if _, code, err := c.do("GET", "/api/tasks/"+url.PathEscape(made.ID), nil, ""); err == nil && code/100 == 2 {
		c.follow = *follow
		return c.waitTask(made.ID, *approve, *timeout, *poll, cc.asJSON, out, errOut)
	}
	return c.waitSaved(id, made.ID, *timeout, *poll, cc.asJSON, out, errOut)
}

// waitSaved waits on GET /api/templates/{id}/status, the one read a run-only token may make.
func (c *cliClient) waitSaved(tplID, taskID string, timeout, poll time.Duration, asJSON bool, out, errOut io.Writer) int {
	deadline := time.Now().Add(timeout)
	last := ""
	var lost cliLost
	defer cliStopNote(errOut, fmt.Sprintf("stopped waiting; task %s goes on", taskID))()
	for {
		var st struct {
			Task       string `json:"task"`
			Status     string `json:"status"`
			TestStatus string `json:"test_status"`
			AutoResume *bool  `json:"auto_resume"` // an older controller does not say
			CapKind    string `json:"cap_kind"`
		}
		raw, code, err := c.do("GET", "/api/templates/"+url.PathEscape(tplID)+"/status", nil, "")
		if err == nil && code/100 != 2 {
			err = apiError(code, raw)
		} else if err == nil {
			err = json.Unmarshal(raw, &st)
		}
		if err == nil && st.Task != taskID {
			err = errors.New("another run of this saved task started; follow it in the web UI")
			code = 409
		}
		if err != nil {
			if stop, _ := lost.giveUp(); stop || code == 401 || code == 403 || code == 404 || code == 409 || time.Now().Add(poll).After(deadline) {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliConnError
			}
			time.Sleep(poll)
			continue
		}
		lost.ok()
		if st.Status != last {
			fmt.Fprintf(errOut, "%s: %s\n", time.Now().Format("15:04:05"), st.Status)
			last = st.Status
		}
		switch st.Status {
		case "done", "failed", "cancelled":
			if asJSON {
				fmt.Fprintln(out, string(raw))
			} else {
				fmt.Fprintf(out, "%s %s, tests: %s\n", taskID, st.Status, firstNonEmpty(st.TestStatus, "none"))
			}
			if st.Status != "done" || st.TestStatus == "failing" {
				return cliFailed
			}
			return cliOK
		case "awaiting_approval", "awaiting_answers":
			fmt.Fprintf(errOut, "task %s needs a person (%s); open it in the web UI\n", taskID, st.Status)
			return cliNeedsYou
		case "paused_cap":
			fmt.Fprintf(errOut, "task %s is paused at %s\n", taskID, capAdvice(st.CapKind))
			return cliNeedsYou
		case "interrupted":
			if st.AutoResume != nil && !*st.AutoResume {
				fmt.Fprintf(errOut, "task %s was interrupted; resume it in the web UI\n", taskID)
				return cliNeedsYou
			}
		}
		if time.Now().Add(poll).After(deadline) {
			fmt.Fprintf(errOut, "timeout: task %s is still %s\n", taskID, st.Status)
			return cliTimeout
		}
		time.Sleep(poll)
	}
}

// cliTaskWait attaches to a task that is already running: same output and exit codes as `task run --wait`.
func cliTaskWait(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task wait", flag.ContinueOnError)
	approve := fs.Bool("approve", false, "approve the plan when it is ready")
	timeout := fs.Duration("timeout", 2*time.Hour, "stop waiting after this long")
	poll := fs.Duration("poll", 5*time.Second, "how often to check")
	follow := fs.Bool("follow", false, "also print the task's log lines as they come (to stderr)")
	pos, c, code := cliStart("task wait", "ID [--approve] [--follow] [--timeout 2h]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	c.follow = *follow
	return c.waitTask(pos[0], *approve, *timeout, *poll, cc.asJSON, out, errOut)
}

// cliTaskLogs prints a task's event log; --follow keeps printing new lines until the task ends or needs a person.
func cliTaskLogs(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task logs", flag.ContinueOnError)
	follow := fs.Bool("follow", false, "keep printing new lines until the task ends")
	fs.BoolVar(follow, "f", false, "short for --follow")
	poll := fs.Duration("poll", 3*time.Second, "with --follow: how often to check")
	pos, c, code := cliStart("task logs", "ID [--follow]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	var last *TaskEvent // the newest event printed; the task keeps only its last 400, so an index would stall
	var lost cliLost
	for {
		var t struct {
			Status     string      `json:"status"`
			AutoResume bool        `json:"auto_resume"`
			CapKind    string      `json:"cap_kind"`
			Events     []TaskEvent `json:"events"`
		}
		_, err := c.getJSON("/api/tasks/"+url.PathEscape(pos[0]), &t)
		if err != nil {
			var api cliAPIErr
			if stop, _ := lost.giveUp(); stop || !*follow || errors.As(err, &api) && api.code < 500 {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliErrCode(err)
			}
			time.Sleep(*poll)
			continue
		}
		lost.ok()
		var evs []TaskEvent
		evs, last = newEvents(t.Events, last)
		for _, ev := range evs {
			if cc.asJSON {
				b, _ := json.Marshal(ev)
				fmt.Fprintln(out, string(b))
			} else {
				printEvent(out, ev)
			}
		}
		if !*follow {
			return cliOK
		}
		switch t.Status {
		case "done", "failed", "cancelled", "awaiting_approval", "awaiting_answers":
			fmt.Fprintf(errOut, "task is %s\n", t.Status)
			return cliOK
		case "paused_cap":
			fmt.Fprintf(errOut, "task is paused at %s\n", capAdvice(t.CapKind))
			return cliOK
		case "interrupted":
			if !t.AutoResume {
				fmt.Fprintln(errOut, "task is interrupted; resume it in the web UI")
				return cliOK
			}
		}
		time.Sleep(*poll)
	}
}

// cliTaskAnswer answers what the task is waiting on: the planner's questions (one answer per question, in order;
// "-" or "" leaves it to the planner) or the oldest question a working agent asked (all words form one answer).
func cliTaskAnswer(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task answer", flag.ContinueOnError)
	note := fs.String("note", "", "with the planner's questions: anything else the planner should know")
	pos, c, code := cliStart("task answer", `ID "ANSWER"... [--note TEXT]`, fs, &cc, args, 1, -1, out, errOut)
	if c == nil {
		return code
	}
	id, answers := pos[0], pos[1:]
	var t cliTaskView
	if _, err := c.getJSON("/api/tasks/"+url.PathEscape(id), &t); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	var path string
	var body any
	if msgID, q, _, ok := t.pendingAsk(); ok {
		a := strings.TrimSpace(strings.Join(answers, " "))
		if a == "" {
			fmt.Fprintf(errOut, "error: write an answer to: %s\n", q)
			return 2
		}
		path, body = "/agent-answer", map[string]string{"id": msgID, "answer": a}
	} else if t.Status == "awaiting_answers" {
		var qs []Question
		for i := len(t.Messages) - 1; i >= 0; i-- {
			if t.Messages[i].Kind == "questions" {
				qs = t.Messages[i].Questions
				break
			}
		}
		if len(answers) > len(qs) {
			fmt.Fprintf(errOut, "error: %d answers for %d questions\n", len(answers), len(qs))
			printQuestions(t, errOut)
			return 2
		}
		m := map[string][]string{}
		for i, a := range answers {
			if a = strings.TrimSpace(a); a != "" && a != "-" {
				m[qs[i].ID] = []string{a}
			}
		}
		if len(m) == 0 && strings.TrimSpace(*note) == "" {
			printQuestions(t, errOut)
			fmt.Fprintln(errOut, "error: give at least one answer, in the order of the questions")
			return 2
		}
		path, body = "/answers", map[string]any{"answers": m, "note": *note}
	} else {
		fmt.Fprintf(errOut, "error: task %s is not waiting for an answer (it is %s)\n", id, t.Status)
		return cliFailed
	}
	b, _ := json.Marshal(body)
	rb, status, err := c.do("POST", "/api/tasks/"+url.PathEscape(id)+path, strings.NewReader(string(b)), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if status/100 != 2 {
		fmt.Fprintln(errOut, "error:", apiError(status, rb))
		if status == 401 || status == 403 {
			return cliConnError
		}
		return cliFailed
	}
	fmt.Fprintf(out, "%s: answer sent\n", id)
	return cliOK
}

// newEvents returns the events after last, the newest one printed, and the new newest. A task keeps only its last
// 400 events, so the log is a sliding window and an index into it would stall: events are matched by time and text.
func newEvents(evs []TaskEvent, last *TaskEvent) ([]TaskEvent, *TaskEvent) {
	start := 0
	if last != nil {
		start = len(evs)
		for i := len(evs) - 1; i >= 0; i-- {
			if evs[i].Time.Equal(last.Time) && evs[i].Text == last.Text {
				start = i + 1
				break
			}
			if evs[i].Time.Before(last.Time) {
				start = i + 1 // the printed event is gone from the window: the newer ones are new
				break
			}
			start = i
		}
	}
	if n := len(evs); n > 0 {
		ev := evs[n-1]
		last = &ev
	}
	return evs[start:], last
}

func printEvent(w io.Writer, ev TaskEvent) {
	lvl := ""
	if ev.Level != "" && ev.Level != "info" {
		lvl = strings.ToUpper(ev.Level) + " "
	}
	fmt.Fprintf(w, "%s %s%s\n", ev.Time.Local().Format("15:04:05"), lvl, ev.Text)
}
