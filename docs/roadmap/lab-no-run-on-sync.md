---
title: Mirror syncs no longer start a lab run on the main cluster
status: Built (this PR); proved by the first mirror sync after it that starts no Lab run
size: S
manual: This is the lab's own wiring; TestLabWorkflowNeverRunsOnPush checks the triggers, and only a real Gitea sync shows the rest.
---
`.gitea/workflows/lab.yml` started `smoke,inspect,features` against the main cluster on every commit of `dev` that the mirror synced. With many merges a day those runs overlapped timed work there (run 293 disturbed a model-load measurement). The push trigger is gone: a run starts by hand (**Run workflow**, all inputs unchanged) or on the nightly schedule.

Syncs start no run at all, rather than one on `lab2`. A run tests the build its controller is running, not the commit that was synced, so a run per sync mostly repeated the same check, and `lab2` is used for disruptive tests that a surprise run would disturb too.

Effect on promotion: none while `OUTPOST_REQUIRE_LAB` is off. With it on, `lab/features` appears only on the commit the controller runs during a nightly or hand-started run, so update the lab controller to the dev build to be promoted first.
