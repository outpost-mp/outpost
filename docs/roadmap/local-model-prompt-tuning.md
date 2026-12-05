---
title: Tune planner, worker, fixer and tool prompts for local models
status: Built (this PR); offline eval only, real local models untested
size: M
release: 1.0
manual: Offline cases run in every go test (cmd/outpost/prompt_eval_test.go); real models are scored by hand with testing/prompt_eval.py on the lab cluster
---
From `reviews/prompt-tuning.md` (2026-12-05), items P1 to P6 in the parts that did not need a design change. Mark has no Claude key, so these target local models (7 to 32B).

- **Planner (P1, P2).** On any retry a local planner is held to the plan's JSON shape (`planSchemaFor` in `planjson.go`), narrowed to the answers still allowed: no questions after it asked or when unattended, `need_files` only while the project index is in use, at most 12 subtasks, 6 assumptions, 2 questions with 2 to 4 options, difficulty an enum. `plannerSystem` puts the rules small models break most (one subtask per file, spelled-out interfaces, at most 12 subtasks) first in a numbered list and moves rare fields (setup, build, delete, rename, preview) into an "Only if needed" block.
- **Workers (P5).** The worker prompt ends with the exact `<<<FILE path>>>` blocks to fill, one per assigned file, in order (`answerSkeleton` in `tasks_dispatch.go`). Extra files a worker writes were already dropped.
- **Fixer (P6).** `failureFocus` (`test_focus.go`) puts the first failing test and the summary line above a long test output for pytest, unittest, go test, jest and cargo test, and the fix prompts say to fix that one first (`tasks_fix.go`, `agent.go`).
- **Tools (P4).** Every cluster, web, project and thread tool description is "Returns X. Use when: Y. Not for: Z (use other_tool)", under 60 words, with an example value per parameter. `clusterSystem` is shorter.
- **Text-written calls (P3, in part).** `textToolCalls` also reads Qwen's `<function=…><parameter=…>` form, `parameters` for `arguments`, arguments written as a JSON string, an answer that is only a JSON call (plain or fenced) and `name(key="v")` alone on a line. Fences, quoted lines, unknown tools and the cap of 5 are unchanged.
- **Project chat actions (P3, in part).** `[start task]`, `[start thread]`, `[to thread]` and `[start research]` are read with spelling variants (`action_blocks.go`); `[start task]` and `[start thread]` may lose their closing tag at the end of an answer. The prompt says plainly that the blocks are text, not tools.
- **Eval.** `cmd/outpost/prompt_eval_test.go` (text-call forms, action blocks, plan schema, planner answers, failure focus, worker skeleton, tool descriptions) and `testing/prompt_eval.py` with `testing/prompts/` for real models.

Not built: per-model choice between native tools and text blocks (P3 in full), thinking on or off per call kind (P7), prompt-prefix ordering (P8; the date already changes only daily), the outside-text box (P9, owned by the tainted-answer work). **Untested:** every change here against a real local model; whether the schema on retries helps thinking models; the `test_focus.go` patterns against real runner output beyond the fixtures; Windows and macOS.
