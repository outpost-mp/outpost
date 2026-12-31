---
title: A stuck CI fix goes on and gets more to read
status: Built (this PR); untested with real models and real GitHub
size: S
manual: Covered by unit tests with a stub model (TestCIFixGoesOnAfterAnAttemptThatChangedNothing and two beside it); the real case needs a repository and a model.
---
Follows ci-fix-until-passing, after a local model ended its first fix attempt without a change and nothing followed.
Such an attempt now counts and the next one starts, told what was tried, without tools after a stopped one. A fix reads
the code at the lines the log names and the task's own diff, with a question about unused code (`projects_ci_fix.go`).
The repair of a base branch is asked up to three times. A task left stuck by an earlier version gets the Try again
button at the controller's next start (`POST /api/tasks/{id}/ci-more` presses it). Not built: running the repository's
own lint step by itself; the project's format or lint check does it when set.
