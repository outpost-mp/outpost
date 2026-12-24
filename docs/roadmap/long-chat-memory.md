---
title: What long chats remember
status: Built (this PR); measured with one 4B model on a cloud machine, untested on the real cluster
size: M
manual: Needs a real model for an hour or more; testing/chat_memory/README.md says how to run it by hand
---
A chat longer than the model's context sends the model only its newest messages. This item measures what the model still gets right about the rest, and changes what stands in for it.

**The test** (`testing/chat_memory/`, `cmd/outpost/chat_memory_grade_test.go`). Eight made-up conversations with facts, numbers, names, decisions, corrections, a pasted file and rules for the answers early on, then small talk until all of that is out of the context, then twelve questions each. Answers are checked with patterns, not by another model.

Results with Qwen3.5 4B (Q4_K_M), a context of 8,192 tokens and twice the small talk (`OUTPOST_MEMORY_FILL=2`), right answers out of 12:

| Conversation | Before | Now, run 1 | Now, run 2 |
| --- | --- | --- | --- |
| tune-move | 11 | 12 | 12 |
| tune-code | 6 | 12 | 12 |
| tune-trip | 8 | 11 | 12 |
| held-kitchen | 3 | 12 | 12 |
| held-server | 0 | 12 | 11 |
| held-novel | 1 | 11 | 11 |
| fresh-garden | 1 | 11 | 12 |
| fresh-band | 1 | 12 | 12 |
| **All 96** | **31** | **93** | **94** |

The change was tuned on the tune conversations. The wrong answers of the held ones were looked at once in between, so only the two fresh ones are truly unseen. The runs leave out the time limit on writing notes, because the test machine writes only about 2 tokens a second; with the limit, the code before lost more. Between the two runs only what a node with a measured speed is asked for changed, which the test has none of.

**What went wrong before.** The model rewrote one summary of about 250 words every few turns.

- Each rewriting lost something. In one conversation the summary turned into advice to "return focus to travel planning", without the flight, the hotels or the children in it.
- Small talk took up the room: how to get wax out of a tablecloth stood where the booking code had been.
- Once the summary was full it was cut at its end, which is where the newest facts were.
- A message counted only with its first 1,500 characters, so the end of a pasted file was never read.
- Asked about something that was lost, the model often made an answer up.

**Now** (`cmd/outpost/chat_summary.go`).

- **Notes instead of a summary.** The model writes only the lines that are missing, one fact each, and they are added below the ones there are. It rewrites them only when they outgrow their room (1,800 to 6,000 characters, by context size; less on a slow node, which also writes fewer at a time so that it gets done), at about two thirds of it. That is also less to write, so the wait before an answer is shorter. General questions and tips are left out.
- **Passages word for word.** The cut messages are searched for the words of the newest message (`excerpts`, on the word index the knowledge bases use), and up to 1,000 to 4,000 characters of matching passages go in front of it. This costs no model call and brings back the lines of a file, which no notes can hold.
- Passages stand in front of the question: behind it, the small model sometimes answered an old question that came back with them.
- Web addresses in the passages do not count as written by the person, old text cannot imitate Outpost's own marks, and lists of old code runs are taken out.
- A chat saved with an old summary keeps it as the first of its notes.

**Left.** A question that shares no word with what was said, and whose answer is not in the notes, is still lost. A 4B model sometimes has a rule in front of it and does not follow it. Only one model, one context size (8,192 tokens) and English conversations were measured.

Tests: `chat_summary_test.go`, `chat_memory_grade_test.go` (the files in every run, the grading by hand).
