---
title: A spending cap per project
status: Built (this PR); untested with the real Claude and OpenRouter APIs
size: M
manual: Covered by the Go test TestProjectSpendingCap; no lab check spends at a project's cap
---
A project has its own monthly cap on paid model calls (project settings, owner only), checked beside the controller's
cap: the one with less room decides. Task calls hold their estimate under it (`capFit`), and a task at it pauses
(`cap_kind: project`) until it is raised. Project chat, drafts, reviews, second opinions and web searches are cut short
or refused; those hold nothing, so calls made at the same moment can pass it together, as with the monthly cap. Spend
is kept per project in the ledger. Code: `project_cap.go`, `cap_hold.go`.
