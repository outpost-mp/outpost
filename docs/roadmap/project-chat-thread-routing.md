---
title: Make the project chat pick threads for reviews, tasks for builds
status: Built (this PR); offline eval only, real local models untested
size: M
release: 1.0
checks: project.thread-routing
---
A real-model probe on the lab (controller 1.4.15, qwen3-coder-30b, two rounds, probe script kept in the project files) scored 3 of 14: the model never wrote `[start thread]`, only `[start task]` ("Create a parser module..."), left answers empty or as a bare "Started:", and then every follow-up and report step failed. Built on PR 435 (action-block parsing), not instead of it.

- **Prompt (`projects_chat.go`, `project_route.go`).** The project chat's rules now open with "Choose what fits": answer, thread, task or `[to thread]`, each with a one-line example, the thread example before the task rules. "built, changed, fixed or checked" became "files built, changed or fixed" (the word "checked" read as "review"). Threads and the old single conversation get no routing text.
- **Deterministic backstop (`routeBlocks`).** If the owner's newest message has a review word (review, investigate, look into, explain, audit, research, compare, assess, evaluate, summarise, write up, why) and no build word (add, implement, create, build, fix, change, refactor, rename, delete, update, make, write a test...), each `[start task]` the model wrote becomes a thread (title from the owner's message, brief = the message plus the task text) with a note. A task started in answer to a thread's report ("Thread answered...") is dropped with a note. When both kinds of word appear the task stays (the safe side).
- **Empty answers (`guardEmptyAnswer`).** An answer with no text, task, thread, research, offer or code run is a failed answer (retry offered). The bare "Started:" is "Started a task for this:" or "Started N tasks:".
- **Eval.** `TestPromptEvalProjectRouting`, `...ReviewIntent`, `...ProjectGuidance` and `...EmptyAnswerGuard` in `cmd/outpost/prompt_eval_test.go`. Lab check `project.thread-routing` (write tier, needs a model) makes a throwaway project, sends a review request and a follow-up, and cleans up even when tasks run: it cancels the project's active tasks, waits, then deletes (the server's 409 while a task runs is unchanged).

Not built: moving a model's new thread to `[to thread]` when the owner names an existing thread (the probe's follow-up cases already passed); a per-model native-tools choice. **Untested:** every change against a real local model (the gaming node reruns the lab check); keyword lists beyond English; Windows and macOS.

- 2026-12-17: `splitThreadBlocks` also accepts `[review thread]`, `[task thread]` and a few similar tags (qwen3-coder-30b wrote them); `[to thread]` is untouched. Known limit: a follow-up written as `[task thread]` opens a second thread. The lab check now puts a parser file in the project first.
- 2026-12-24: the lab check failed in 2 of 3 tries because the model wrote the review itself in the project chat. Seen again with a real qwen3-coder-30b (2 bits) on a cloud machine: it read the file with its tool and then answered, a long way after the rule in its system prompt. `threadReminder` now repeats the rule at the end of what the model reads, right before the owner's message, when that message asks for a review, an investigation or a write-up, asks for no change to files, and does not say "here" or "briefly". On that machine all 5 tries started a thread, against 4 of 7 without it (the lab: 1 of 3). Untested on the cluster.
