---
title: Internal addresses in pasted links are admin-only
status: Built (this PR)
size: S
release: 1.0
manual: Covered by Go tests (TestWebPrivateAllowedForAdminsOnly); needs a LAN page to try by hand
---
Fable review T1-7, owner approved 2026-12-05 ("build 1-4"). The setting *Allow admins' pasted links to reach internal addresses* now applies only to admins: "Add from link" (`handleChatDocURL`) and the links a task's planner reads (`webContext`, by the task's owner) refuse loopback and LAN addresses for every other account, even with the setting on.
