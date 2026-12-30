---
title: The model's "Plan only" is checked against the owner's words
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests (TestOnlyTheModelSaysPlanFirst in cmd/outpost/project_click_test.go); how often real models mark plain orders needs a cluster run
---
A local 35B wrote "Plan only" on a task for "add median()", and the task waited with "you asked for a plan", which was not
true. The project chat's model may mark a task like that because the words that Outpost knows for it are English only.

- **The mark is left out** when the owner's last request is in English and has no word that may mean a plan or a wait
  (`mayWantPlan` in `cmd/outpost/project_plan_only.go`). The list of such words is wide on purpose ("first", "show me",
  "how", "don't", "propose").
- **It stands in every other case:** another language, a message that cannot be told, or nothing of the owner's to go by.
  The plan then waits as before, but says that the model took it so (`Task.PlanMarked`), and one click starts it.
- What `asksForPlan` reads in the owner's own words did not change.

Limits: "Only add median()" has a word of the list, so a mark on it still counts. A language in plain letters that shares
English verbs and none of the listed small words can pass for English.
