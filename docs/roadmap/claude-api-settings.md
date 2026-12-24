---
title: Claude API settings: key test, monthly cap, a model list that keeps up
status: Built (this PR); untested against the real Claude API
size: M
release: 1.0
e2e: claudekey.py, usability4.py, stashdrop.py
---
The owner asked (2026-12-24) for a way to test a Claude key, a place to change the monthly cap, a Claude model list that keeps up with new models, and the last "stash" wording gone.

- **Key test** (`claude_settings.go`, `POST /api/claude/test`, admins): reads Anthropic's model list with the typed or saved key, then asks the chosen model for one token, because the list also answers for an account without credit. Saving a key tests it. Nothing is asked in Local-only mode, and only the free part at the monthly cap.
- **Monthly cap** beside the cap per task in the Claude card. It is the cap from the Usage page (Claude and OpenRouter together, every task and chat, per calendar month).
- **Model list** from `GET /v1/models`, saved in `settings.json`, read again at most once a day and only when an admin opens the web UI. That API has no prices: they stay in `internal/llm/claude_models.go`, and a model that is not there is counted at the highest known price of its line. The chosen default never changes by itself.
- **Claude calls no longer send a temperature.** Current Claude models answer 400 to any value but the default, so planning, fixing and reviews with Claude would have failed.
- **Artifacts** instead of Stash in error messages, log lines, prompts and the web address (`#/artifacts`; `#/stash` links still open it). Kept: the `data/stash` folder, `/api/stash`, saved field names and the names inside the code, so older data, scripts and backups work.

Untested: the real Claude API (the build box has no key), only a stub that follows its documentation.
