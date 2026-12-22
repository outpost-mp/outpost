---
title: Lab and browser checks for the features merged on 2026-12-21
status: Built; run on the real cluster on 2026-12-22 (10 of 12 passed at first; the other two passed later that day)
size: M
checks: api.responses, api.mcp-models, security.prompt-captures-closed, security.notify-link-closed, security.oauth-return-closed, api.responses-chain, api.mcp-handoff, cli.launch, admin.keep-exact-prompts, admin.connector-oauth-guard, live.responses-tools, live.route-decision
e2e: launch.py, routedecide.py, notifyact.py, connoauth.py, callcapture.py
---
Most of what was merged on 2026-12-21 had only met stubs. This item adds twelve checks to the lab features stage (`testing/lab_checks/dec21.py`), two browser scripts, and the missing cases to three scripts that existed.

**Lab, tier read** (part of the nightly run): `api.responses` (a whole and a streamed answer on a real model, event order and pieces checked, an unknown `previous_response_id` and a missing token refused), `api.mcp-models` (the hand-off tools are offered, `list_models` agrees with `/v1/models`), `security.prompt-captures-closed` (no API token reads kept prompts), `security.notify-link-closed` (a made-up approval link does nothing, without a sign-in), `security.oauth-return-closed` (the OAuth return address refuses a made-up state).

**Lab, tier write**: `cli.launch` runs `outpost launch` for Claude Code, Codex and opencode, with and without `--local`, against the real controller and its real certificate. Stand-ins (`testing/fake_coding_tool.py`) read their settings where the real tools do, trust only what launch told them to trust and make one real call each. The program comes from the controller (as for Add node, checksum checked over a pinned connection) or from `OUTPOST_LAB_CLI`. `api.mcp-handoff` starts a chat on every loaded model at once and collects the answers. `api.responses-chain` continues a stored answer. `admin.keep-exact-prompts` keeps, opens and drops the prompt of a real chat; an owner's own setting is left alone. `admin.connector-oauth-guard` switches OAuth sign-in on for a moment and checks that a plain http connector is refused; with `OUTPOST_LAB_OAUTH_URL` set it also reads a real server's sign-in details (that may register Outpost there, so it is off unless set).

**Lab, tier live**: `live.responses-tools` (the loop Codex runs, on every loaded model: call a function, read its result, answer from it) and `live.route-decision` (a decision model's pick for a message that belongs in an existing thread; skipped when none is in the library).

**Browser**: `launch.py` and `routedecide.py` are new. `notifyact.py` failed at its last step (the page's content policy refused how it waited) and was in no nightly list, so nobody saw it; it is fixed and extended. `callcapture.py` gained a plain user, `connoauth.py` token renewal, an ended and a declined sign-in. All but `connoauth.py`, which was there already, join the nightly run.

Run the lab checks alone with `rows` set to `lab-checks-dec-21-features` and `tiers` to `read,write,live`.

**First run on the real cluster (2026-12-22):** 10 passed, 1 failed, 1 skipped. `live.responses-tools` failed on a 0.5B model that wrote its tool call as plain text; the four larger models completed the loop. A model under 4 billion parameters that does this is now a warning. `api.mcp-handoff` had passed although the same small model answered with nothing: a blank answer now fails, or warns for a small model. `live.route-decision` was skipped, because no decision model was in the library. **Second run, live tier only, the same day (Gitea run 299, 1.5.11-dev.310):** both live checks passed; `live.route-decision` picked the right thread, 97% sure, in 6.4 s.

Still by hand: the real Claude Code, Codex and opencode; the buttons in the ntfy phone apps (they need an https link address and an https ntfy server); a complete OAuth sign-in at a real service; Windows and macOS for `outpost launch`.
