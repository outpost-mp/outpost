---
title: Project chat does not start work twice or keep a settled question open
status: Built (this PR); untested with real models and on the real cluster
size: S
manual: Unit tests (cmd/outpost/project_settled_test.go); how often a real model duplicates work needs a model
---
A finished task's thread carries on by itself only when no other task of the project chat is unfinished and no other
thread is answering it (`othersAtWork`, projects_continue.go); otherwise the project chat is told. A question that asks
for leave to build no longer counts once a plan of that thread was started, so the thread is not listed as waiting and
its card closes (`settles`, project_ask.go). English wording only; a question with other wording stays open as before.
Untested: real models, the real cluster.
