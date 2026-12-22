---
title: Keep exact prompts of recent model calls (admins, off by default)
status: Built (this PR); untested on the real cluster and in Firefox
size: S
release: 1.0
checks: security.prompt-captures-closed, admin.keep-exact-prompts
e2e: callcapture.py
---
Survey 2026-12b idea 12, approved by Mark 2026-12-21. Settings → Chat → Keep exact prompts (Off, 10, 25 or 50 calls) keeps, for chat answers only (calls whose context carries a `captureIDs` collector), the request (`InferenceSpec` without the chat cache key, pictures as notes) and reply of recent model calls in the controller's memory only (`callcapture.go`), for 24 hours, at most 512 KB each. Admins read them from the setting's list or from **View** on an answer (`GET /api/calls`, `GET /api/calls/{id}`, not in `userAny`). Chat answers record the ids of their kept calls (`ChatMsg.Calls`) and show **Exact prompt kept** to every reader for a day. Off drops everything; imports never turn it on; changes and every opened call are audited; the routes take a browser session, not an API token. A Fable review of the diff (2026-12-21) asked for those last three and for keeping room for the reply.
