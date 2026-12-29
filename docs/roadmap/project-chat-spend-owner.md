---
title: Project chat costs on each person's Usage page
status: Built (this PR); untested on the real cluster and with a real paid planner
size: S
manual: Needs a shared project and a paid planner; `spend_person_test.go` covers the ledger.
---
What a person spent in a project outside its tasks (project chat, drafting instructions, a pull request review) and on a chat's web search was recorded without an owner, so it was missing from a non-admin's Usage page. It is now theirs: the project's owner keeps one entry per project, and each other person has one of their own (`spendIDFor` in `spend.go`). What was recorded before stays without an owner.

The limit on a project chat message counted bytes, so text in other alphabets was refused early. It counts characters now.
