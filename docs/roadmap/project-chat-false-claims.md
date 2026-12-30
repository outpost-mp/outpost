---
title: Project chat says what was approved, run and still waiting
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Wording given to models and matched from the owner's words; unit tests cover it, no lab check reads a model's claims
---
Faults found by running the project chat with a paid planner. A limit such as "don't change the README" no longer makes work
wait as a plan-only request (project_plan_only.go). A finished task's report tells the thread that the owner approved
the plan and which command Outpost ran on which node (projects_continue.go). The line on a status post names what still
waits from before (project_status_post.go). Underscores in file names stay. The phrase lists are English only; a
model's "Plan only" mark covers other wordings.
