package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestParseWhen(t *testing.T) {
	for in, want := range map[string]string{
		"every Monday at 09:00":             "Every Monday at 09:00",
		"Mondays at 9":                      "Every Monday at 09:00",
		"every monday and thursday, 6pm":    "Every Monday and Thursday at 18:00",
		"every monday and thursday at 6pm":  "Every Monday and Thursday at 18:00",
		"every weekday at 8:30 a.m.":        "Every weekday at 08:30",
		"Monday to Friday at 07:15":         "Every weekday at 07:15",
		"weekends at noon":                  "Every Sunday and Saturday at 12:00",
		"every day":                         "Every day at 09:00",
		"daily at 12am":                     "Every day at 00:00",
		"every night":                       "Every day at 02:00",
		"every night at 11":                 "Every day at 23:00",
		"every night at 2":                  "Every day at 02:00",
		"every evening at 7":                "Every day at 19:00",
		"every morning":                     "Every day at 09:00",
		"every 6 hours":                     "Every 6 hours, day and night",
		"every 4 hours from 02:00":          "Every 4 hours, day and night, starting at 02:00",
		"hourly":                            "Every hour, day and night",
		"weekly":                            "Every Monday at 09:00",
		"weekly on Friday at 16:00":         "Every Friday at 16:00",
		"every week on tue at 10:00":        "Every Tuesday at 10:00",
		"monthly on the 1st at 3am":         "Monthly on day 1 at 03:00",
		"every month on day 31":             "Monthly on day 31 at 09:00 (the last day in shorter months)",
		"on the 15th of every month, 09:00": "Monthly on day 15 at 09:00",
		"monthly":                           "Monthly on day 1 at 09:00",
		"Every Monday at 09:00.":            "Every Monday at 09:00",
		// Anything that cannot be run as asked is refused.
		"every other Monday":                      "",
		"every week day":                          "Every weekday at 09:00",
		"every night at 12":                       "",
		"Friday night at 12":                      "",
		"every morning and evening":               "",
		"every morning and every night":           "",
		"every Monday morning and Friday evening": "",
		"every 2 hours in the morning":            "",
		"every hour at night":                     "",
		"every 3 hours nightly":                   "",
		"every 2 weeks":                           "",
		"every 5 hours":                           "",
		"the first Monday of the month":           "",
		"tomorrow at 9":                           "",
		"at 9":                                    "",
		"on the 1st":                              "",
		"every day at 9 and 17:00":                "",
		"0 9 * * 1":                               "",
		"every Monday until June":                 "",
		"every 10 minutes":                        "",
		"daily except Sunday":                     "",
		"every Monday at 25:00":                   "",
		"every Monday, but not in August":         "",
		"":                                        "",
		"every quarter":                           "",
		"every Monday at 9 New York time":         "",
		"monthly on the 40th":                     "",
		"every 6 hours on weekdays":               "",
		"monthly on the last day of the week":     "",
	} {
		s, _, err := parseWhen(in)
		got := ""
		if err == nil {
			got = s.words()
		}
		if got != want {
			t.Errorf("parseWhen(%q) = %q (%v), want %q", in, got, err, want)
		}
	}
}

func TestRecurringAsk(t *testing.T) {
	for msg, want := range map[string]bool{
		"Check the dependencies every Monday":                        true,
		"Review the dependencies every Monday":                       true,
		"Run the security check daily at 3":                          true,
		"Summarise new issues weekly.":                               true,
		"Schedule a check of the links":                              true,
		"Why does the daily build fail?":                             false,
		"Add a weekly report page":                                   false,
		"Fix the schedule of the trains in data.py":                  false,
		"Every Monday, list the open issues":                         true,
		"Check every Monday at 9 that the links work":                true,
		"Review the function that runs every hour and list its bugs": false,
		"Review the schedule the trains use":                         false,
		"Review main.go and list bugs. It runs every night.":         false,
	} {
		if got := recurringAsk(msg); got != want {
			t.Errorf("recurring(%q) = %v", msg, got)
		}
	}
	if clearThreadAsk("Review the dependencies every Monday") {
		t.Error("a recurring request starts no thread at once")
	}
}

func TestProjectScheduleCard(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	dropThreadReportsAtCleanup(t, c)
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.slot <- struct{}{} // tasks wait
	ch := g.start(t, `{"text":"Check the dependencies every Monday","project_id":"proj_a"}`, "sA")
	t.Cleanup(func() { waitThreadsIdle(t, c) })
	scope := offerScope{project: p}
	block := "I put up a card.\n[schedule task]\nWhen: every Monday at 09:00\nTitle: Check dependencies\nList outdated dependencies in go.mod.\n[/schedule task]"
	// The model also started it: that would run at once, unasked.
	m := c.projectBlocks(p, ch.ID, block+"\n[start task]\nList outdated dependencies in go.mod.\n[/start task]", scope, false)
	if len(m.Schedules) != 1 || len(m.Threads)+len(m.Tasks) != 0 || strings.Contains(m.Text, "[schedule") {
		t.Fatalf("%+v", m)
	}
	s := m.Schedules[0]
	if s.When != "Every Monday at 09:00" || s.Title != "Check dependencies" || s.Prompt != "List outdated dependencies in go.mod." {
		t.Fatalf("%+v", s)
	}
	if len(c.templates) != 0 {
		t.Fatal("saved without a click")
	}
	// Nor as a thread, nor with its title above it; and not when the times are refused.
	for _, also := range []string{"[start thread]\nTitle: Deps\nBrief: List outdated dependencies in go.mod.\n[/start thread]",
		"[start task]\nTitle: Check dependencies\nList outdated dependencies in go.mod.\n[/start task]"} {
		if x := c.projectBlocks(p, ch.ID, block+"\n"+also, scope, false); len(x.Threads)+len(x.Tasks) != 0 {
			t.Errorf("ran at once: %q", also)
		}
	}
	other := strings.Replace(block, "every Monday", "every other Monday", 1)
	if x := c.projectBlocks(p, ch.ID, other+"\n[start task]\nList outdated dependencies in go.mod.\n[/start task]", scope, false); len(x.Threads)+len(x.Tasks) != 0 {
		t.Error("refused times ran at once")
	}
	// A tool-call spelling makes the card too.
	call := "<tool_call><function=schedule_task><parameter=when>every day at 8</parameter><parameter=brief>Check the links.</parameter></function></tool_call>"
	if x := c.projectBlocks(p, ch.ID, call, scope, false); len(x.Schedules) != 1 || x.Schedules[0].Prompt != "Check the links." {
		t.Errorf("tool call: %+v", x)
	}
	// Only the person's own links are opened by a run, in whatever form they were typed.
	own := offerScope{project: p, own: func(k string) bool { return k == pageKey("https://example.local/a") }}
	x := c.projectBlocks(p, ch.ID, "[schedule task]\nWhen: daily\nRead https://Example.local/a/ and https://example.local/other\n[/schedule task]", own, false)
	if len(x.Schedules) != 1 || len(x.Schedules[0].OwnURLs) == 0 || slices.ContainsFunc(x.Schedules[0].OwnURLs, func(u string) bool { return strings.Contains(u, "other") }) {
		t.Errorf("own links: %+v", x.Schedules)
	}
	// Times Outpost cannot run make no card, and the answer says so.
	bad := c.projectBlocks(p, ch.ID, "[schedule task]\nWhen: every other Monday\nCheck.\n[/schedule task]", scope, false)
	if len(bad.Schedules) != 0 || !strings.Contains(bad.Text, "Nothing was scheduled") {
		t.Fatalf("%+v", bad)
	}
	if said := c.projectBlocks(p, ch.ID, "I've scheduled it for Mondays.", scope, false); !strings.Contains(said.Text, scheduledNothingNote) {
		t.Errorf("claim without a card: %q", said.Text)
	}

	ch.mu.Lock()
	msg := chatFromProjectMsg(m)
	msg.ID = "m_card"
	ch.Messages = append(ch.Messages, msg)
	ch.mu.Unlock()
	path := "/api/chats/" + ch.ID + "/schedule"
	body := `{"msg":"m_card","card":"` + s.ID + `","act":"save"}`
	tok := g.want(t, 200, "POST", "/api/apitokens", `{"name":"full"}`, "sA")
	var made struct{ Token string }
	json.Unmarshal([]byte(tok), &made)
	g.want(t, 401, "POST", path, body, "bearer "+made.Token) // a program never saves it
	g.want(t, 404, "POST", path, body, "sB")                 // nor another person
	g.want(t, 200, "POST", path, body, "sA")
	g.want(t, 200, "POST", path, body, "sA") // a second click saves nothing more
	if len(c.templates) != 1 {
		t.Fatalf("%d saved tasks", len(c.templates))
	}
	tpl := c.templates[0]
	if tpl.Request.Planner != "auto" || tpl.Request.Project != "proj_a" || tpl.NextRun == nil || !tpl.ModelWrote || tpl.Schedule.words() != s.When {
		t.Fatalf("%+v %+v", tpl, tpl.Schedule)
	}
	ch.mu.Lock()
	got := ch.Messages[ch.msgIndex("m_card")].Schedules[0]
	ch.mu.Unlock()
	if got.Saved != tpl.ID || got.Next.IsZero() {
		t.Fatalf("%+v", got)
	}
	// The run plans a request a model wrote: none of its links is read unless the person gave it.
	if written, known := c.templateWritten(tpl.ID); !written || known("https://example.local/x") {
		t.Error("a chat's schedule is model text")
	}
	// A copy keeps the mark, and so does an edit; what the person adds is theirs.
	g.want(t, 200, "POST", "/api/templates", `{"name":"copy","request":{"prompt":"List outdated dependencies in go.mod.","planner":"auto","project":"proj_a"}}`, "sA")
	if written, _ := c.templateWritten(c.templates[1].ID); !written {
		t.Error("a copy of a chat's schedule is model text")
	}
	g.want(t, 200, "POST", "/api/templates/"+tpl.ID, `{"request":{"prompt":"List outdated dependencies in go.mod. See https://example.local/mine","planner":"auto","project":"proj_a"}}`, "sA")
	written, known := c.templateWritten(tpl.ID)
	if !written || !known(pageKey("https://example.local/mine")) {
		t.Error("an edit keeps the mark, and an added link is the person's")
	}
	g.want(t, 200, "POST", path, body, "sA") // an older tab, after the edit
	if len(c.templates) != 2 {
		t.Fatalf("%d saved tasks", len(c.templates))
	}
	g.want(t, 200, "POST", path, `{"msg":"m_card","card":"`+s.ID+`","act":"dismiss"}`, "sA")
	g.want(t, 404, "POST", path, body, "sA")
}
