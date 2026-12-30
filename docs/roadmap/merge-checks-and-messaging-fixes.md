---
title: Merge checks on a second server, and messaging faults
status: Built (this PR); untested on the real cluster, with a real Gitea or Forgejo and with a real bot
size: S
manual: Faults found by reading the code; each has a unit test that failed before the fix, with stand-in servers.
---
Faults from the whole-repository read of December 29.

- **A cut-off list counted as green.** A project can have its checks on a second server (Gitea, Forgejo). Outpost reads the newest 50 runs there. When the pull request's commit was not among them, the server counted as having nothing to say, so *Always allow* could merge without a card although a run had failed. A list that was cut off now makes the result unknown: the card comes, says so, and offers no *Always allow*. Whether it was cut off is judged by the server's own count, or by a full page where it sends none. (`workflowServer.Runs`, `otherChecks`)
- **Two servers named GitHub.** A saved API named `github` hid the project's own GitHub from the workflow tools. The exact name wins now; a name that fits both is refused.
- **A CI fix was skipped** with "the branch has changed" when the project's own files had been moved to the base branch for another task's start. They go back to their branch first.
- **An answer sent twice** in Telegram or Discord when the bot's connection was made again in the moment the answer had been sent.
- **Connecting a plain project to git** no longer lets a `.git` folder among its files replace the clone's own. No way to put one there is known; this is a second lock.

**Left as it is:** on a server that cannot pick out one commit's runs and has more than 50, every merge asks.
