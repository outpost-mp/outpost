package main

// A model that says "I'm starting a task" and writes no block for it starts nothing. It is asked once more for the
// same answer with the block. When the second answer has none either, the first one stays, with startedNothingNote
// above it. A node's model is asked on a node; a paid model only through the call that checks the spending caps.

import (
	"context"
	"log"
	"strings"
)

const (
	sayStartAgain = "You wrote that you are starting work, but your answer has no block, so nothing was started. " +
		"Write your whole answer again. If the owner asked for this work and it was not started before, include the block for it, written as described above. " +
		"Otherwise do not say that you are starting anything."
	askedAgainNote = "The first answer said it was starting work but had no block for it, so the model was asked again."
	sayStartClip   = 4000 // of the first answer, as it is given back to the model
)

// saysStartOnly reports whether an answer to owner says that it is starting work and holds nothing that would start it.
func saysStartOnly(owner, text string) bool { return claimsStart(text) && !holdsStart(owner, text) }

// holdsStart reports whether text has a block that starts or passes on work, read as projectBlocks reads it: a block
// that only repeats the example in the instructions starts nothing.
func holdsStart(owner, text string) bool {
	masked, _ := maskQuoted(text)
	rest, asks := splitTaskBlocks(plainBlockTags(masked))
	rest, research := splitResearchBlocks(rest)
	rest, threads := splitThreadBlocks(rest)
	rest, sends := splitToThreadBlocks(rest)
	rest, scheds := splitScheduleBlocks(rest)
	_, short := splitShortTasks(rest)
	asks, threads, sends, research, _ = dropTemplates(owner, append(asks, short...), threads, sends, research)
	return len(asks)+len(threads)+len(sends)+len(scheds) > 0 || research != ""
}

// mayAskAgain: the answer is to something the owner wrote, and starts no work a second time (Regenerate).
func (c *Controller) mayAskAgain(chatID, text string) bool {
	if owner, _ := c.ownerAsk(chatID); owner == "" || !saysStartOnly(owner, text) {
		return false
	}
	ids, _, tasks, _ := c.earlierWork(chatID)
	return len(ids)+len(tasks) == 0
}

// askNodeAgain asks a node's model once more, without tools. again is "" when the answer still starts nothing; said is
// that answer, "" when no node could give one.
func (c *Controller) askNodeAgain(ctx context.Context, chatID, pref string, hist []ChatMessage, first string) (again, said string) {
	var want func(string) bool
	for _, m := range hist {
		if len(m.Images) > 0 {
			want = c.chatNodeVision
		}
	}
	node, err := c.acquireChatNode(ctx, chatID, pref, want, errNoVisionChat, chatWait)
	if err != nil {
		log.Printf("chat %s: the model was not asked again: %v", chatID, explainErr(err))
		return "", ""
	}
	defer c.releaseNode(node)
	ctxTok := c.nodeCtx(node)
	maxOut := min(projectChatOut, ctxTok/2)
	msgs := append(append([]ChatMessage(nil), hist...),
		ChatMessage{Role: "assistant", Content: clip(first, sayStartClip)}, ChatMessage{Role: "user", Content: sayStartAgain})
	out, err := c.runInferenceJob(ctx, node, InferenceSpec{Messages: fitHistory(msgs, (ctxTok-maxOut)*3), Params: InferenceParams{MaxTokens: maxOut}}, "Project chat", projectChatMax)
	if err != nil {
		log.Printf("chat %s: the model was not asked again: %v", chatID, explainErr(err))
		return "", ""
	}
	owner, _ := c.ownerAsk(chatID)
	return startingAnswer(owner, out.Text), out.Text
}

// startingAnswer is the second answer when it can be used: it holds a block that starts something.
func startingAnswer(owner, text string) string {
	if !holdsStart(owner, text) {
		return ""
	}
	return strings.TrimSpace(text)
}
