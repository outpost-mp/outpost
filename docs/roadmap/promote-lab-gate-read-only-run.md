---
title: The promotion lab gate accepts the lab's read-only run
status: Built (this PR); runs on GitHub only, and the gate stays off until OUTPOST_REQUIRE_LAB is set
size: S
manual: A workflow rule; the shell test was tried by hand against real commit statuses.
---
With `OUTPOST_REQUIRE_LAB` on, `promote.yml` asked for `lab/update = success`, which the lab posts only after an update stage a person starts, so turning the gate on would have stopped the nightly promotion. It now passes a commit when `lab/update` or `lab/features` is `success` and `lab/features` did not fail on it; the read-only run posts `lab/features` for every dev build. A commit the lab has not run on waits and the newest one that passed is promoted. Nothing changes while the variable is unset. Two nightly browser scripts no longer depend on what earlier scripts left behind (`storagechats.py` clears its own chat by id, `manyperf.py` counts one node when an earlier script added a second). From the 2026-12 improvements list, REL-2 and FIX-2.
