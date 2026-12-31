---
title: Reviews and merges that need nobody to answer
status: Built (this PR); untested with a real model and on the real cluster
size: M
manual: Go tests on a stand-in GitHub with a scripted model (agent_delete_test.go); whether a small model uses the tool well needs a run on the cluster.
---
Found when Outpost reviewed a pull request of its own on the real cluster: the change had two roadmap files for one thing, the fixer
could not delete one, emptied it, asked a person to delete it, and waited for good.

**`delete_file`** (`agent_delete.go`) for every agent that can write: fix rounds, the single agent, a later try. One file at a time, never a folder,
with the path checks of the write tools. It goes through `removeFile`, as a plan's deletions do, so the commit has it and Undo, a later
try and Changes know of it. A run that is there to make tests or checks pass deletes no test. A long file that was there before the task and
whose text went nowhere else counts as a loss (`Task.Dropped`, `holdLosses`), so a person looks before the commit; where nobody
watches, the deletion is refused instead, because holding the result would stop the review (the look before the commit still holds a result that loses such a text in another way). A file that the pull request itself added is free to go.

**No questions where nobody watches** (`nobodyWatches`): a fix or a repair that belongs to **Review it** or to merging by itself gets
the answer a scheduled run gets, "decide yourself", and the thread notes the question. A task that a person started still asks, and
so does a fix after failing checks in a project that does not merge by itself.

Not covered: fixes in one request without tools (agent mode off, or a model that cannot use tools) can still not delete a file. They
never ask, so they do not wait. Plans delete files with their own list.
