---
title: Node faults found by a code read (2026-12-28)
status: Built (this PR); untested on the real cluster
size: S
manual: Timing faults that only a test with a stopped clock or a hanging connection shows; unit tests cover each one
---
A Claude model read the code for bugs; each claim below was first shown by a failing test.

- **Making room never deletes a model that cannot be had again now** (`reclaimableLocked`): one kept in a network folder that is offline, one that would come from Hugging Face while Local-only mode is on, and a file that only has the name of a library model. The clean-up list for the whole cluster leaves out the last kind too.
- **A workspace taken into use while the janitor measures it stays** (`closeIdleWorkspace`). A command now holds its workspace before it makes the folder, and waits for a deletion that has begun.
- **A command that ended in time is not reported as timed out** because its last output took long to send. What counts is whether the time limit ended the command.
- **Pause now stops only the jobs that ran when it was pressed.** They were collected after the pause had been reported over the network, so a job that began after a quick Resume could be stopped too.
