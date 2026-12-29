---
title: The nightly release starts earlier, with a spare start
status: Built (this PR); works once it is on main, and the first real night is the test
size: S
manual: A schedule of GitHub Actions; the check for an earlier run of the same night was tried here with a stand-in gh, the start times only show on GitHub
---
`promote.yml` was set for 07:30 UTC, and GitHub started it 7 to 10 hours late (14:24, 14:44 and 18:03 UTC on 2026-12-26 to 28). The lab's nightly runs at 08:30 to 09:15 UTC test `main`, so they missed that day's fixes. It is now set for 23:17 UTC (about 6 PM in Indianapolis, 7 PM in summer), with a second start at 03:17 UTC. Whichever comes first promotes; the other one sees that a scheduled run of that night (from 23:00 UTC) has ended, and does nothing, also when that run failed or found nothing ready. A run by hand does not count.

Nothing in the repository waits for the old time: the lab's runs, the browser and upgrade tests (04:43 and 05:11 UTC) and the release check each have their own start. What changes: a release now goes out before that night's browser and upgrade tests of `dev` instead of around the same time. They never held a promotion back.

**Found and left:** with a delay of 10 hours the first start still comes after the lab's runs. Moving those later would close that gap.
