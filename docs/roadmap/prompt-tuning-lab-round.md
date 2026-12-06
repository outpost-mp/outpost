---
title: Prompt tuning round 2, from the first real-lab baselines
status: Built (this PR); the fixes are untested on real models until the gaming node re-runs prompt_eval.py
size: S
release: 1.0
manual: Offline wording checks run in go test (prompt_eval_test.go); real models are scored by hand with testing/prompt_eval.py on the lab cluster
---
Follow-up to `local-model-prompt-tuning`. The first real runs (saved in `testing/prompts/baseline.json`) gave qwen3-coder-30b 83% right first tool, 50% valid plans first try, median 89 s, and qwen3.5-9b 87%, 75%, 104 s. Misses: "switch node01 to ..." and "free up memory" got status or list calls instead of `load_model` / `unload_model`; qwen3-coder split one file across subtasks; the 9B wrote bad `depends_on`.

- **Load and unload.** `clusterSystem` now says to call `load_model` / `unload_model` straight away with the node and model as the person wrote them (the app already resolves names loosely, asks the person to confirm, and returns the choices on a wrong name), and no longer says to use only names the tools returned. The tool and parameter descriptions say the same.
- **Planner.** Rule 1 says a path appears in one subtask's `files` only (a big file still goes to one subtask), rule 4 spells out what `depends_on` holds (ids of other subtasks in this plan, never itself, an unknown id or a cycle; tests depend on the code they test), and the prompt ends with a one-line self-check before the JSON.
- **Measuring P3 and P7.** `/v1/chat/completions` now reads llama.cpp's `chat_template_kwargs.enable_thinking: false` (the call asks a thinking model not to think). `testing/prompt_eval.py` gets `--nothink` and `--text-tools` experiment flags, and reads the tools system prompt from `cluster_tools.go` so the probe always uses the shipped wording.
- **Not changed, on purpose.** P3 (native tools vs text blocks per model) and P7 (thinking per call kind) are not switched on by default: that needs the two experiment runs per model first. P8 (prefix order) needs no change: project chats already put tasks, threads and files after the newest message, and the chat date is the only changing text before the stable parts and changes daily.

**Untested:** all of it against a real model.
