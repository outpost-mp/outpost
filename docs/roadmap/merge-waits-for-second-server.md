---
title: Always allow notices a second server that has not started its tests
status: Built (this PR); untested on the real cluster and with a real Gitea or Forgejo
size: S
manual: Needs a real second server that is slow to start; covered by a unit test with a stand-in server.
---
Owner's choice, 2026-12-30. GitHub can be green while the project's second server (a Gitea mirror, say) shows no run for the commit. That is normal where its runs are started by hand or nightly, and a skipped test where it is only slow.

*Always allow* now asks when that server normally tests each change by itself but has not started on this commit. "Normally" is read from its newest 50 runs: one started by a push to a branch of this project (not the base branch), or by a pull request where that server also has the project's pull requests. A pull request opened on a mirror does not count. Otherwise it merges as before. A yes on the card still merges when the server has started or passed meanwhile, and not when something failed. (`otherResult`, `testsEachChange`)

**Left as it is:** when the newest 50 runs hold none of the project's changes (its first pull request, or a very busy server), the habit is not seen and nothing is asked. After the server is told to stop testing each change, the card keeps coming until the old runs are no longer among the newest 50. A change that a workflow skips on purpose, by its path say, gets the card too.
