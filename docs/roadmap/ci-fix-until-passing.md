---
title: Keep fixing until the CI checks pass
status: Built (this PR); untested on real GitHub
size: S
manual: The limit is covered by a unit test (TestCIFixCap); watching real checks needs a real repository and token.
---
A task's fix attempts after failing CI checks went from 2 to 10 per request, and a project can set another number
(1 to 50) under Project settings → Checks (`ci_fix_limit`, `projects_ci.go`). The limit is read at each failure, so a
change applies to a watch that is already running. A follow-up starts the count again. Spending caps still apply. When the
planner changes no file, the failed GitHub Actions jobs are run again (not on other hosts or other apps' checks). When the
fixing stops, the thread has a Try again button (`POST /api/tasks/{id}/ci-more`) and a link to the limit. Changes row 41.
