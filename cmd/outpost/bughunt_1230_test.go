package main

// Faults between the fixes of the whole-repo read (PRs 1201 to 1214), each shown here first.

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// A thread that answers right after a start must not put its report in the place of those still waiting on the disk.
func TestReportAtAStartKeepsTheWaitingOnes(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	fastContinue(t, time.Hour)
	c, _, main, ths, _ := projectWithThreads(t, "Alpha", "Beta")
	threadReports.Lock()
	delete(threadReports.m, main.ID)
	threadReports.Unlock()
	main.mu.Lock()
	main.Unreported = []keptReport{{ID: ths[0].ID, Title: "Alpha", Text: "The licence is missing."}}
	main.saveLocked()
	main.mu.Unlock()
	c.loadChats() // the start
	c.addReport(main.ID, threadReport{id: ths[1].ID, title: "Beta", text: "Fine."})
	saved := func() (ids []string) {
		m := c.getChat(main.ID)
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, k := range m.Unreported {
			ids = append(ids, k.ID)
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{ths[0].ID, ths[1].ID}
	slices.Sort(both)
	if got := saved(); !slices.Equal(got, both) {
		t.Fatalf("saved %q, want %q", got, both)
	}
	c.resumeWaiting()
	if got := reportsOnTheWay(main.ID); !got[ths[0].ID] || !got[ths[1].ID] {
		t.Errorf("on the way %v", got)
	}
	if got := saved(); !slices.Equal(got, both) {
		t.Errorf("saved %q after the start, want %q", got, both)
	}
	threadReports.Lock() // both are told
	delete(threadReports.m, main.ID)
	threadReports.Unlock()
	if c.keepReports(main.ID); len(saved()) != 0 {
		t.Errorf("still saved after they were told: %q", saved())
	}
}

// What waited in a chat that is brought back from its second copy is taken up as at a start.
func TestRestoredChatTakesUpWhatWaited(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	fastContinue(t, time.Hour)
	c, _, main, ths, _ := projectWithThreads(t, "Alpha")
	threadReports.Lock()
	delete(threadReports.m, main.ID)
	threadReports.Unlock()
	main.mu.Lock()
	main.Unreported = []keptReport{{ID: ths[0].ID, Title: "Alpha", Text: "The licence is missing."}}
	main.saveLocked()
	path := c.chatsDir() + "/" + main.ID + ".json"
	main.deleted = true
	main.mu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.lostCopyPath(main.ID), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	c.chatMu.Lock()
	delete(c.chats, main.ID)
	c.chatMu.Unlock()
	if err := c.restoreLostChat(main.ID); err != nil {
		t.Fatal(err)
	}
	if !reportsOnTheWay(main.ID)[ths[0].ID] {
		t.Error("the report that waited is forgotten")
	}
}

// The waiting messages are delivered only by a controller that has its address and waits for its nodes (c.began).
func TestWaitingMessagesAreTakenUpAfterTheStart(t *testing.T) {
	b, err := os.ReadFile("controller.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	began, notice := strings.Index(src, "c.began = time.Now()"), strings.Index(src, "go c.noticeAtStart()")
	if began < 0 || notice < 0 || notice < began {
		t.Errorf("noticeAtStart runs at %d, before the start is noted at %d", notice, began)
	}
}

// Messages that a first catch-up folded away stay folded: what the project chat answered for the owner must still be said.
func TestSecondCatchUpKeepsWhatWasAnsweredForThem(t *testing.T) {
	c, _, main, ths, since := awayRig(t, "Alpha", "Beta", "Gamma")
	ths[2].Messages[1].At = since.Add(-time.Second)
	card := &AskCard{Questions: []Question{{Question: "Which licence?"}}}
	main.Messages = append(main.Messages, ChatMsg{ID: "k", Role: "assistant", Text: "Answered.", Known: &KnownAnswer{Answer: "MIT"}, At: since.Add(2 * time.Minute),
		Status: &StatusPost{Items: []StatusItem{{Kind: "thread", ID: ths[0].ID, Title: "Alpha", State: "done", Ask: card}}}})
	if !c.markSeen(main, time.Now()) {
		t.Fatal("no catch-up")
	}
	said := func(cu *CatchUp) (n int) {
		for _, si := range cu.Post.Items {
			if si.Ask != nil && si.State == "done" {
				n++
			}
		}
		if !strings.Contains(cu.Post.Summary, "answered 1 question") {
			t.Errorf("summary %q", cu.Post.Summary)
		}
		return n
	}
	if _, cu := catchOf(main); said(cu) != 1 {
		t.Fatalf("the first: %+v", cu.Post.Items)
	}
	later := time.Now().Add(time.Hour)
	for _, th := range ths[:2] {
		th.SeenAt = later
	}
	ths[2].Messages[1].At = later
	if !c.markSeen(main, later.Add(time.Hour)) {
		t.Fatal("no second catch-up")
	}
	if _, cu := catchOf(main); said(cu) != 1 {
		t.Errorf("the second: %+v", cu.Post.Items)
	}
}

// Two files of one name on the same message, from two folders, are two files.
func TestFilesOfOneNameOnOneMessageBothGo(t *testing.T) {
	msgs := []ChatMsg{{ID: "1", Role: "user", Text: "compare them", Docs: []DocInfo{{Name: "a.csv", File: "x"}, {Name: "a.csv", File: "y"}}}}
	if f := filesForThread(msgs, "compare them"); len(f.docs) != 2 {
		t.Errorf("%+v", f.docs)
	}
}

func TestHereDocWordsWithDashesAreClosed(t *testing.T) {
	for _, fine := range []string{"cat > f <<END-OF-FILE\nx\nEND-OF-FILE", "cat > f <<'v1.0'\nx\nv1.0", "cat > f <<\"END OF FILE\"\nx\nEND OF FILE"} {
		if got := closeHereDocs(fine); got != fine {
			t.Errorf("%q became %q", fine, got)
		}
	}
	if got := closeHereDocs("cat > f <<END-OF-FILE\nx"); got != "cat > f <<END-OF-FILE\nx\nEND-OF-FILE" {
		t.Errorf("left open: %q", got)
	}
}
