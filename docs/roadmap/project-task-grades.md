---
title: Project task grades on real models
status: Built, with a first round of tuning from its results; lab cluster runs under way
size: M
release: 1.0
checks: tasks.grade
---
A set of 32 realistic project tasks that is run from request to download on the cluster's own models and graded by hidden checks, so planning, retries and fix rounds can be tuned from what really fails.

- **The set** (`testing/task_grade/tasks/`): Python, JavaScript, Go, shell, HTML and data files; new projects, vague requests, bug fixes, changes to a given project, tests, documentation and a follow-up; easy to hard. Each file holds the request, the starting files, a right answer and the checks. `testing/task_grade/selftest.py` proves that the right answer passes and the starting files do not.
- **Grading** is by running the result, with no judge model. The checks are sent to a node that allows commands after the task has ended, so no model sees them. A result says how it went wrong; "Outpost's own tests pass but a check fails" is its own class, because there the user is misled.
- **The runner** (`testing/grade_tasks.py`, `testing/task_grade/runner.py`) approves the plan, answers questions with the planner's own recommendation, sends follow-ups, records models, node builds, attempts, fix rounds and times, and deletes the task. `report` compares two runs. A dropped cluster is "not scored", never a wrong answer.
- **Lab stage.** Features tier `tasks` (hand-started, refused on a schedule): stages `features`, tiers `tasks`, rows `project-task-grades`; inputs `grade_tasks` and `grade_planner`. It stops in time for the runner's limit and prints the tasks left for the next part. It reports and does not fail on a low score.
- **Without a cluster:** `testing/task_grade/rig.sh` starts a controller and node with a real model on one Linux machine.

**Tuning from the first results (qwen3-coder-30b, 2026-12-23).** What failed, and what changed:

- *One investigation per symptom.* A four-bug report on a 50-line file was planned as four investigations; one of them re-ran a growing version of the same command until its 20 minutes were nearly over. Side-by-side investigations are now one (`foldInvestigations`), an investigation gets 12 tool calls and 8 minutes instead of 30 and 20, the planner is told not to investigate what the files already show, and any agent that makes the same call three times with nothing changed is stopped (`agentRun.loop`).
- *A plan that became one giant step.* A last "assemble the package" subtask listed every file again, so merging by shared files joined all 12 subtasks. Such a subtask now loses the files others write, or goes (`dropWrapUps`).
- *Every file written again because one was missing.* An answer without one file, or with a rightly empty `__init__.py` or `requirements.txt`, was thrown away whole and asked for again, up to three times. Finished files are now kept and only the missing ones asked for (`generateSubtask`).
- *Half a file saved as done.* An answer that stopped at the length limit counted as complete. The file it was writing is now dropped (`Response.FileBlocks`), and asked for with twice the room. Reviews and fixes drop it too.
- *Tests that expect the bug.* A worker shown code with a mistake wrote a test that asserts the mistake. Workers and reviewers now see the user's own words beside the planner's instructions, and test files are to take expected values from those.
- *Minutes between two steps of a long fix round.* Over its window, an agent dropped one old tool result per step, and a local model then read everything after it again (5,800 tokens, about 5 minutes on a slow node). It now makes room for several steps at once (`compactMsgs`).
- *A node said it has Go, and its commands could not find it.* A node started from a shell reports tools from that shell's PATH, but a sandboxed command got only the standard one, so tests failed with "go: not found" and the fixer looked for Go instead of the bug. The folders of found tools that a command may read anyway (`/usr`, `/opt`, `/snap`) now end its PATH (`hostToolBins`).
- *Ten minutes of the same two lines.* Asked again for a plan, the model wrote one shell command over and over inside an instruction, up to the 8,000 token limit. A task call whose last 5,000 characters are one repeated piece is now stopped and asked again, warmer and with that reason (`tasks_repeat.go`); lists in the plan's JSON shape have limits.
- *A new plan because two steps waited for each other.* A cycle, a wait for itself or for an unknown step is now taken out of the plan (`repairDeps`) instead of asking for all of it again.
- *A program that does not compile, handed over as done.* When no usable plan comes and one agent does the whole request, nobody had written a test command, so nothing was run at the end. The usual one for the project now is (`usualTestCommand`), with fix rounds.
- *Workers guessed at the project they were adding to.* A worker saw its own files and those of the subtasks it depends on, not the rest of an existing project. Asked to add a CSV export, one made up the fields of a type in another file; on the cluster, one made up a field name of a given JSON file. Workers and reviewers now get the rest of the project too, up to about 3,000 tokens, longer files shortened to their declarations (`restOfProject`).
- *Ten minutes of tests.* A worker wrote one test function per wrong month until its answer was cut off. Test files are now asked for with at most 10 short tests, and fewer after a cut-off.
- *"package roman" beside "package main".* Two workers chose different packages for one folder and nothing compiled. A Go worker is now told the folder's package (`goPackageNote`).
- *A tiny model reviewing a large one.* In 8 of 9 tasks a 0.5b model's review of a 30b or 35b model's work was unusable at least once, and a review it does give replaces the better version. A reviewer may now be at most one size class below the writer (`mayReview`); without one the review is skipped.
- *Fix rounds that only talked.* In 3 of 19 tasks a fix round ended with no file changed, and the task ended there with failing tests. The fixer is now reminded once to make the change (`noChangeNote`).
- *The smallest model wrote the main file.* With three tasks at once the 35b was planning for another one, so a 0.5b model got the program's main file, and hours of fix rounds followed. Normal and hard subtasks now wait up to 10 minutes when only models two size classes below the best ready one are free (`weakWait`); easy ones still go anywhere.
- *Half the time spent on thinking that was thrown away.* The 35b planner used up its thinking share with no answer 26 times in 80 minutes, and each time was asked again without thinking. After two of those in one task, that node's model answers directly for the rest of the task (`maxThinkCuts`).
- *A Go project without go.mod.* No subtask had it, so nothing compiled, and the fixer made it with `go mod init` in a command whose files are not kept. The first Go subtask of a new project now gets it (`addGoMod`), and the result of such a command says that the file has to be written.
- *Half a file in, a different program out.* An existing program was cut to fit a 4,096 token context, and the rewrite moved an option that had worked. A subtask now waits up to 10 minutes for a ready node with room for the files it changes and builds on (`roomyNodes`), and workers are told that what the request does not mention must keep working.
- *A command that was written and never connected.* The instructions said "Update `main.go`", and the subtask's file list did not have it, so the worker could not. Existing files that instructions change and no subtask lists are now added (`addForgottenFiles`).
- *Three tries on the model that cannot do it.* After two answers without the files, a subtask goes to a stronger model when one is ready, and to the planner only if that fails too (`errTooWeak`).
- *A leftover debug program.* A fixer put a small program beside a Go package to try something, and nothing compiled after that. Such a file is now refused, with the reason (`goPackageClash`).
- *No screenshots: "Socket path too long".* The browser's temp folder was under the job folder, whose path is too long for its socket. It now gets a short one in `/dev/shm` when needed (`shortTmpSh`).
- *Tried and dropped:* asking the model at the end whether the result meets the request. It called a correct project wrong on every point.

**On the lab cluster before this tuning** (2026-12-23, planner qwen3.6-35b, Outpost 1.5.11-dev.310, one node on 1.5.13-dev.344): 7 of 19 graded tasks right. First part, one task at a time: 4 of 10, 65% of the checks, 17 minutes a task. Second part, three at a time: 3 of 9, 76% of the checks, 29 minutes a task. Five were wrong although Outpost's own tests passed. JavaScript tasks are not scored there, since no node that allows commands has Node.js.

**After the first tuning** (same day, 1.5.14-dev.376, three at a time): the first part got 2 of 9 right and 57% of the checks. Before, it ran one task at a time, when the largest model wrote most of the code, so the two do not compare; what went wrong is in the last points above.

**Untested:** Windows and macOS nodes as workers or for grading.
