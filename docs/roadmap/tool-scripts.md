---
title: Scripts that call several tools in one step
status: Built (this PR); checked with real 4B and 9B models on a CPU; untested on the real cluster
size: L
release: 1.5
e2e: toolscript.py
---
A local model can write one short Python-like script that calls the chat's other tools as functions and gets back only what the script prints (the `tool_script` tool, `cmd/outpost/chat_script.go`). Several calls then cost one turn of the model, and a long result stays in a variable instead of the model's context. It is offered in project conversations and in chats that have connectors, saved web APIs or saved servers, for models above 3B with a context of 6,000 tokens or more; a plain chat's request is unchanged.

This is the smaller version of survey idea 14 (2026-12-21). The survey's version ran the script as real Python in the node sandbox and needed a new channel from the node back to the controller's tools. Here the script never leaves the controller machine: it runs in an embedded interpreter (`internal/toolscript`, Starlark from the vendored `github.com/canonical/starlark`, which counts steps and allocations) that has no files, network, imports or clock. The only thing a script can do is call a tool, and each call goes through the same `dispatch` function in `chatWithToolset` that a direct call uses, so approval cards, the outside-text rules and who is offered which tool hold unchanged. A "no" on a card ends the script. `run_code` cannot be called from a script, a script cannot start a script, and a script written as text in an answer is never run.

The interpreter runs in a child process (`outpost script-child`, the binary started again with an empty environment; JSON lines over its stdin and stdout), not inside the controller. The review of the first version found scripts the interpreter's own limits cannot stop: comparing, hashing or printing a small value that holds itself many times over runs inside the interpreter's Go code, where nothing is counted and a cancel is not seen. A child can be ended: by its own watchdog (run time and heap), by the controller's timer, or when the answer is cancelled. Tool calls come back to the controller over the pipe, so the child never holds a key or a connection.

Limits: 16 tool calls per script and 32 per answer, 1,000,000 steps, 32 MB counted memory, 10 seconds of the script's own run time and 30 seconds per answer (waiting for a tool or a card does not count), 8,000 characters of script, 256 MB of heap in the child (it is ended outright when the whole process holds twice that), two scripts at a time on the controller. What the child sends is not trusted: the controller keeps its own count of the calls, ends a child that does not read or does not answer, and serves no call after a "no".

Because models write Python, not Starlark, the script is rewritten first for the habits that failed most in the probe: `import json`, `x is None`, f-strings, chained comparisons (`1 <= n <= 12`), a connector tool called by its short name or with a positional argument, and a JSON result used as data (`issue["title"]`) without `json.loads`.

Checked with real models on 2026-12-22 (`TestScriptProbe` in `cmd/outpost/chat_script_probe_test.go`, run by setting `OUTPOST_SCRIPT_PROBE_URL` to a llama-server; Qwen3.5 4B and 9B, Q4_K_M, thinking off, 8,192-token context, CPU only, a stub issue-tracker connector with 20 issues; prompt tokens are summed over the answer's requests):

| Job | Model | With scripts | Without |
| --- | --- | --- | --- |
| Many calls (which of issues 1 to 12 mention a timeout) | 4B | 2 of 3 right, 1,600 to 9,600 tokens | 0 of 3 right, 13,900 to 15,400 |
| | 9B | 2 of 2 right, 3,900 to 5,200 | 2 of 2 right, 13,600 |
| One call, then counting | 4B | 3 of 3 right, 4,100 | 3 of 3 right, 1,500 |
| | 9B | 2 of 2 right, 3,500 | 2 of 2 right, 1,500 |
| One call | both | all right, 1,990 | all right, 1,430 |
| Two calls in a row | both | all right, 3,900 to 4,000 | all right, 3,100 to 3,200 |

So scripts decide whether a small model can do a job that fans out over many items, and cost a little (about 280 tokens per request, and sometimes a script that was not needed) on the others. That is why the tool is offered only where such jobs happen. Few runs, one stub connector, one model family; the 4B runs used the build before the review fixes.

Untested: the real cluster, models other than Qwen3.5 4B and 9B, thinking switched on (the probe ran with it off to fit a CPU), project conversations with a real model, Windows and macOS controllers.
