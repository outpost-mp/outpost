---
title: The December 25 fixes did not slow Outpost
status: Built (this PR); measured on a cloud machine with made-up data, untested on the real cluster and on small boards
size: S
manual: cmd/outpost/perf_work_test.go holds the two fixed costs (sh testing/run_all.sh perf); the comparison itself was made by hand
---
About 350 fixes were merged on 2026-12-25. Version 1.5.19 and the development version after them (480e7444) ran side by side on one 4-core cloud machine, each on its own copy of the same data, and every measurement went back and forth between the two.

**No difference** (none that stands out from how much the machine varies by itself):

- start with five years of data (1.6 s), memory, and 60 of the web UI's requests on that data;
- saving, uploading, searching, signing in, a full backup (7.8 s for 330 MB);
- a chat message until it reaches the model (3 ms; 0.5 s in a chat of 4,000 messages) and until the answer is done, also through the outside API;
- a command on a node (33 ms), a whole task (17 s with the stand-in model), copies of a 1.5 GB model from the controller and between nodes (4 s);
- 300 and 1,000 simulated nodes, 20 accounts at once;
- processor time, wake-ups, disk writes and memory of a cluster nobody uses;
- reading documents of every kind and cutting them into passages;
- the browser: loading, opening every page, redraws with 200 nodes, long answers.

**Slower, and fixed:**

| 20,000 files, or as said | 1.5.19 | After the fixes | Now |
| --- | --- | --- | --- |
| A model lists the project, 12 lines in `.outpostignore` | 38 ms (hidden files were listed too) | 150 ms | 66 ms |
| The same project's files for a prompt | 90 ms | 155 ms | 66 ms |
| A task writes 3,000 new files | 6.5 s | 12.8 s | 4.9 s |
| A task writes a file again in a round of 1,000 files | 0.8 ms | 2.9 ms | 1.3 ms |

- **Hidden files** (`ignoreSet.each`, `codeindex.go`). Every rule was tried on every folder above every file. A folder is now looked at once for the whole list.
- **The list of what a round changed** (`manifestToWriteLocked`, `tasks_rounds.go`). It is saved for every file a task writes, and since the fixes for every later write too, so that an undo spares the work of other tasks. It was read again each time; now the one just saved is used, unless the file on disk is another one.

**Slower, and left:** a task's patch and its hand-off in a project with 900 other tasks take about 18 ms longer, because they now leave out what those tasks changed. Both are made when a person asks for them.

`TestPerfBigProject` (nightly, `sh testing/run_all.sh perf`) keeps the two costs down.
