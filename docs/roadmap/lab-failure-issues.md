---
title: A failed lab run opens a GitHub issue
status: Built (this PR); tested against a stand-in for GitHub
size: S
manual: It needs the lab runner and a GitHub token; what it writes, closes and leaves out is unit tested in testing/lab_unit_test.py.
---
Nightly lab runs could fail for days unseen. `testing/lab_issue.py`, the last step of the four Gitea workflows, keeps one issue per workflow, as `notify-failure.yml` does for GitHub's own. It changes the issue's text instead of adding comments, because a soak may fail twice an hour. An issue closes only when each stage and tier that failed has passed, so a smoke test by hand does not hide a failed update. The repository is public: only names of stages, tiers and checks, run numbers and times are written, and words that do not look like one are dropped. It trusts only issues made by its own token.

Not covered: a runner that is off, a job stopped at its time limit, a cancelled run.
