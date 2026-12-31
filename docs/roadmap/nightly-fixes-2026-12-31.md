---
title: Fixes from the Dec 31 nightly browser tests
status: Built (this PR); checked here in Chromium, Firefox and WebKit, not in real Safari
size: S
e2e: taskbranches.py, robotfinds.py, a11y.py, panextras.py, projresearch.py
---
Three faults of the web UI: a task's **Download .zip** wrapped onto two lines in a pane about 480 pixels wide (below
540 pixels the **Activity** button now leaves the top row; it stays in the ⋯ menu), the counts on the Models page's
filter chips were too faint to read, and a task's Files window stayed open when Ctrl+K led to another page, where
picking a file asked for no task at all. The other failures were tests still expecting a one-row task bar, or not
waiting for what they looked at.

A second round after the full run: in a project thread with the pane open, the thread's name in the top bar could be
squeezed to nothing by the project's name (seen in WebKit with the wider fonts GitHub's machines have); it now keeps
room and the project's name is cut first. finishpr.py no longer assumes pull request numbers, and one Go test read a
task without its lock.

Meanwhile, after the checks on dev went red: TestPullRequestThatFailedGetsAButton took the last message of a task for
the failure, while the watch of the pushed commit may already have written below it. The browser steps for a negative
spending cap and for file names that differ only in capital letters could not pass as they were written.

A third round: in a narrow bar a project thread now hides the project's name, as a phone does, so the thread's name has
room whatever the font; on a phone the list behind a model's file warnings no longer runs off the screen; a member who
followed a link to an admin's settings section could have their settings search emptied a moment later. plannerpick.py
picked a mode before the new chat was drawn.
