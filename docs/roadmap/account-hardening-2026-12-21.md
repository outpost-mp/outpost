---
title: Account hardening from the 2026-12-21 audit, and the public threat model
status: Built (this PR); unit tested
size: S
release: 1.5
manual: Sign-in and account checks covered by TestChangePasswordLockout and TestDisabledAccountCredentials; nothing here needs the cluster.
---
From the 2026-12-21 security audit, five small changes and one document. Wrong guesses at the current password on the change-password route count as failed sign-ins and lock like them (`handleChangePassword`). The model APIs refuse a session or token whose account is gone or disabled (`authAPI`, `authImages`). The route gate judges the same caller the handler will (`identify` falls through to the token when the session's account is gone). A host name a node sends in a later update is cleaned as at connect. A negative file size from a node is refused before the total is checked (`fetchJobFiles`). The threat model is published as `docs/threat-model.md`.
