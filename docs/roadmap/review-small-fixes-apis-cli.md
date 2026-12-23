---
title: Small review findings in the APIs, connectors, command line and the newest features
status: Built (this PR); PowerShell quoting is untested on real Windows
size: S
manual: Covered by Go tests only (review_lows_api_test.go, internal/llm/retry_test.go); the phone Back and Forward step and the sign-in switch: testing/e2e/webfixes3.py
---
The Low findings of the December 2026 line-by-line review for the model APIs, outside services, the command line client and the features merged on 2026-12-21 that were still real (API-3 to API-15, CL-3, CL-4, CL-6, CL-7, D1-2, D1-3, D2-5 to D2-8, D3-5, D3-7, D3-8, D3-10).

- **Pictures:** a picture cancelled while its node was being prepared, or while its file was on the way, stays cancelled. Retry pressed in that moment waits for the old run to end instead of starting a second one beside it. The picture routes under `/v1` follow the allowed browser origins like the other `/v1` routes.
- **Connectors:** two sign-ins in two tabs no longer overwrite each other. A renewed sign-in that cannot be written to disk is logged and shown. An unreadable `connectors.json` is kept as `connectors.json.bad`. A change made while a sign-in is being prepared ends that sign-in.
- **Compatible APIs:** all new system messages count in a stateful chat, not only the first. A forced tool is found by its namespace too, and dropped when it is not offered. Ollama tool results go to the call they answer, and a call without arguments sends `{}`. The Anthropic stream reports the prompt's tokens at the end. `auto` reports the smallest loaded context, because any of those nodes may answer.
- **HTTP APIs:** only an API saved with a loopback address may redirect to loopback.
- **Claude and OpenRouter:** no wait of a minute after the last failed try.
- **Command line:** words that PowerShell reads as something else are quoted for it. `--approve` also approves the plan of a later round. `--follow` prints lines written in the same moment.
- **Web pages:** on a phone, Forward returns to a page picked in the drawer. The connector sign-in switch no longer leaves Settings marked as unsaved. "Fits my nodes" shows the best ten first, like All. A node whose llama.cpp cannot run the 8-bit float cache says so after the load.
