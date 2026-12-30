---
title: Lab check for long fix rounds
status: Built (this PR); untested on the real cluster
size: S
release: 1.6
checks: tasks.fix-rounds
---
A task hard enough to need fix rounds (`testing/lab_checks/fix_rounds/`), to catch answers cut off at the length limit again. It can take over an hour, so it is in the `tasks` tier and started by hand: tiers `tasks`, rows `lab-long-fix-rounds`. It fails only when a cut-off answer kept the task from passing its tests. A model that needs no fix round proves nothing, and the log says so.
