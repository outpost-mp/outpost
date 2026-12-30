---
title: Nightly browser tests pass again
status: Built (this PR)
size: S
release: 1.5
e2e: again_art.py, again_nodes.py, again_settings.py, again_tasks.py, browserpass_new.py, robot.py
---
The nightly run had failed every night. Causes: chats of one size changed order on every look in Settings > Storage (fixed
in the controller, the only change people see); a node that scripts had made fail stayed marked shaky for the scripts
after it (`rigreset.py` now resets node health); two scripts depended on what was there before (programs as connectors left switched on,
a bar drawn anew while being scrolled to; a one-pixel checkbox a newer Firefox would not click); the robot called two things faults that are not (a draft kept with another of
a project's conversations, a page still loading).

2026-12-29: the attack stage now waits for the chats it starts to be answered (a one-job node was still busy when the node stage posted its command), and chatpane.py loads the narrow pane address fresh instead of reloading after a hash change.

2026-12-29, scheduled run: an empty branch label (from the per-task branches) kept its gap in the task bar and cut a long task
name in the pane beside a chat (`web/style.css`); the robot no longer calls the cap box lost when the plan card left because
the plan was approved.

**2026-12-30.** The run after the next promotion was red. Test faults: `sendkey.py` counted the new "read up to here"
request as a send, `projsettings.py` started Chromium in the WebKit job, and `TestGPUCheckRunsOnceForTwoLoads` let the
node write after the test had ended. The chat now scrolls to its end a frame after a change of width, because WebKit
reported "ResizeObserver loop" (seen only on GitHub). The stop tests and `waitmark.py` were already fixed on dev.
