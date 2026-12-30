package main

import (
	"slices"
	"strings"
)

// Regenerate writes the project chat's answer again, but what the earlier version of it started goes on: its threads
// and tasks are not undone. A second go at the same message would start them all over again (seen on the rig: two
// threads became four), and pay for them again. So the new version starts and sends nothing, and keeps the cards of
// what is there. An earlier answer that only sent a message to a thread holds nothing back: Regenerate is how the owner
// says it went to the wrong place.

const (
	regenNote = "Nothing new was started: what the earlier answer started is below. To start more, ask in a new message."
	regenText = "The earlier answer already started this:"
)

// earlierWork is what the earlier versions of the answer being written for chatID started and still exists: threads
// (and of those the ones it only sent a message to) and tasks, and failed, what one of them could not start. All nil for
// a first answer, and when the earlier ones only sent.
func (c *Controller) earlierWork(chatID string) (threads, sentTo, tasks []string, failed string) {
	ch := c.getChat(chatID)
	if ch == nil || !c.isMainChat(chatID) {
		return nil, nil, nil, ""
	}
	ch.mu.Lock()
	var old []ChatMsg
	for _, a := range ch.PendingAlts {
		if len(a.Msgs) > 0 && a.Msgs[0].Role == "assistant" {
			old = append(old, a.Msgs[0])
		}
	}
	ch.mu.Unlock()
	add := func(list []string, id string, there bool) []string {
		if there && !slices.Contains(list, id) {
			return append(list, id)
		}
		return list
	}
	started := false
	for _, m := range old {
		if strings.HasPrefix(m.Error, "could not start") {
			failed = m.Error
		}
		for _, id := range m.Threads {
			there := c.getChat(id) != nil
			threads = add(threads, id, there)
			if slices.Contains(m.SentTo, id) {
				sentTo = add(sentTo, id, there)
			} else {
				started = started || there
			}
		}
		for _, id := range m.Tasks {
			tasks = add(tasks, id, c.getTask(id) != nil)
		}
	}
	if !started && len(tasks) == 0 {
		return nil, nil, nil, ""
	}
	return threads, sentTo, tasks, failed
}
