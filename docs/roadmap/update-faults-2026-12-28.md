---
title: Update and llama.cpp build faults found by a code read (2026-12-28)
status: Built (this PR); untested on the real cluster
size: S
manual: They need GitHub to fail, a rollback that cannot be sent or a trial build on a busy node; unit tests cover each one
---
A Claude model read the code for bugs. These held:

- **A failed look-up of the compatible llama.cpp builds is not "there are none" for an hour.** The last known list stays in use and is looked up again after 10 minutes (`latestReleases`).
- **A llama.cpp build on trial is not rejected for something else** (`trialBlameless`): the node was busy, paused or away, its model was unloaded or replaced, or it ran out of memory. A check call that ran out of time is made again twice, 5 minutes apart. A crash, a bad answer and three unanswered calls on a node with nothing else to do reject the build; after calls that waited behind other work the trial stays open.
- **A rollback of a node that could not be sent no longer holds its version back** from automatic installs, unless another node left that version meanwhile. Left as it is: a rollout that looks for such a rollback in the moment before the send fails still stops.
- **A periodic update check that found another check running is due again at once**, not at the next interval: the other one, pressed by a person, installs nothing by itself.

Two did not hold:

- `ensureRuntimeBuild` may return another build than the one asked for when GitHub cannot be reached. That is on purpose, and its callers compare the build; its comment now says so.
- A fast node may beat one that is a tier higher on normal subtasks when it is the fastest free one and more than three times as fast. Tests ask for that; the comment that said otherwise was wrong and is corrected. It never beats one two tiers higher.
