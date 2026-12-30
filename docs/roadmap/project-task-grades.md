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
- *The scorecard brought the smallest models back.* A subtask counts as clean only when the whole task's tests pass at once, which local models rarely manage, so the 30b was at 4% and lost to a 0.5b "with no data yet". Clean rates now count against the average of the ready models (`centered`), and models under 3B parameters neither write nor review while a medium or large one is ready (`withoutTiny`).
- *A server that never answered counted as done.* The log said "the app did not start", but the project's own tests passed. An app that does not start now gets fix rounds after the tests pass (`appBroken`), unless the node lacks a package or the port is taken.
- *Rewriting a file nobody could see any more.* A plan that split a file deleted it first, and the parts were written from the plan's description. Workers, reviewers and the fixer can now read what deleted files had (`deletedText`).
- *Thinking that was thrown away in every plan.* The planner used up its thinking share each time and then planned without it. The end of that thinking now goes into the second try as notes (`thinkingAsNotes`).
- *A fix that broke the program and its test together.* A script was to take an optional second value; the fixer made it required, changed the test to match, and everything passed. It had only the plan's summary to go by. The fixer now sees the user's own words (`fixRequest`), and the log names tests that a fix changed.
- *A large project overflowed a small planner.* On the first request the planner's prompt had a piece of every file however many there were (about 40,400 characters for 300 files, where a planner with an 8K context has room for 6,144), and the files it asked for were not added. The first request now gets the project index as later ones do (`plannerFiles`), and the file text for fixes stays within its room (`repoSnapshotFirst`).
- *A test command that could never pass.* Asked again for a plan in the JSON shape, the model wrote the rest of the plan into `test_command` as text. Its second line ran as a shell command and failed every time, and the fixer emptied two files over it. Such a plan is now asked for again, and on the last try the text is cut off (`planInCommand`).
- *No screenshots: "Socket path too long".* The browser's temp folder was under the job folder, whose path is too long for its socket. It now gets a short one in `/dev/shm` when needed (`shortTmpSh`).
- *JavaScript tests that were never run* (found 2026-12-25, the first run with JavaScript tasks). A project whose only test file is called test.mjs, or test-csv, csv-test or csv_test with a JavaScript ending, all names that `node --test` looks for, counted as a project without tests, so `npm test` was skipped. Those names now count (`isTestFilePath`). And when one agent does the whole request, `npm test` is now run at the end if the package has a test script and no dependencies (`usualTestCommand`).
- *One browser crash, no screenshots.* Chromium ended with exit 134 once, and the reason shown was a line about D-Bus that it prints on every server. A crashed browser is now started once more, and the reason leaves such lines out (`browserFailed`).
- *Tried and dropped:* asking the model at the end whether the result meets the request. It called a correct project wrong on every point.

**On the lab cluster before this tuning** (2026-12-23, planner qwen3.6-35b, Outpost 1.5.11-dev.310, one node on 1.5.13-dev.344): 7 of 19 graded tasks right. First part, one task at a time: 4 of 10, 65% of the checks, 17 minutes a task. Second part, three at a time: 3 of 9, 76% of the checks, 29 minutes a task. Five were wrong although Outpost's own tests passed. JavaScript tasks are not scored there, since no node that allows commands has Node.js.

**After the first tuning** (same day, 1.5.14-dev.376, three at a time): the first part got 2 of 9 right and 57% of the checks. Before, it ran one task at a time, when the largest model wrote most of the code, so the two do not compare; what went wrong is in the last points above.

The second part, like for like (three at a time, 1.5.15-dev.381): 0 of 9 right, before 3 of 9; 53 of 73 checks, before 54; 22 minutes a task, before 29. The planner wrote 1 subtask instead of 7, and the smallest models still got code through the scorecard, which the points above end. The same nine tasks again on the same build: 2 of 9 right, 49 of 73 checks, 26 minutes a task. So chance alone moves a run of nine tasks by about 2 tasks and 6% of the checks, and none of these three runs shows a real difference. To judge a change, run the tasks at least three times on each build.

**After the second tuning** (same planner, three at a time, 1.5.15-dev.391):

| | Before tuning | After the first tuning | After the second tuning |
| --- | --- | --- | --- |
| First part, 9 tasks (61 checks) | 4 right, 44 checks (one task at a time) | 2 right, 33 checks | 5 right, 57 checks |
| Second part, 9 tasks (73 checks) | 3 right, 54 checks | 0 and 2 right, 53 and 49 checks | 4 and 5 right, 61 and 68 checks |

The second part's two runs after the second tuning passed 88% of the checks, against 70% in the two runs before it, and the ranges do not overlap. One of those checks was a fault in the grader, corrected in between. Together 14 of 27 were right. No subtask needed the planner to write it. What is left, in the order of what it costs:

- *The plan is wrong.* In 9 of the 13 wrong tasks the plan contradicts the request (a wrong formula, a wrong input type). Outpost's own tests follow the plan, so they passed in 12 of the 13. Comparing the plan with the request before the work starts is the next thing to try.
- *Skipped reviews.* 30 of 88 subtasks got no review, because no second node was free for 2 minutes. On a slow node one review took 14 minutes.
- *Not seen:* no task in these runs had an app that did not start, so fix rounds for that are untested on the cluster.

**Checking the plan against the request, tried 2026-12-24.** On 26 plans (8 good, 18 with one mistake, most of them copied from graded runs) with Qwen3.6-35B squeezed to 2 bits on a cloud machine:

- *Asking the planner to check its plan* (listing the problems, or going rule by rule) missed most of the real mistakes and "corrected" formulas that were right, at 1 to 4 minutes a plan. Dropped: a wrong correction is worse than none.
- *Telling the planner that workers see the request, so it need not retell the rules:* it retold them all the same. In 7 runs from request to graded program there was no gain. Dropped; the planner's prompt is unchanged.
- *Telling the workers to compare the instructions with the user's words before they write:* the best of the six ways, but it depends on the model. Qwen3.6-35B wrote 5 of the 18 programs right with a wrong plan, against 2 without the sentence (37 failed checks against 58), and good plans were not harmed; three answers ran to the length limit. Qwen3-Coder-30B, which writes most of the code on a typical cluster, got none of the first 9 right with it. A shorter sentence, and the user's words placed last, did no better than nothing. Not built. The 2-bit models may follow such a sentence worse than the 4-bit ones that a cluster runs.

**A planner's node that crashes** (found by the bad-model tests, 2026-12-24) is waited for, up to 10 minutes, and asked again, up to twice, as in fix rounds; then the task fails with the first error; the error shows no internal code, and an empty answer is called empty when the planner is asked again.

**With JavaScript, on a newer build** (2026-12-25, 1.5.18-dev.493, automatic planner choice, three at a time, a node with Node.js):

- The second part again: 6 of 9 right, 69 of 73 checks, 25 minutes a task. The round before had 4 and 5 right with 61 and 68 checks. That is the best run so far, but one run, and within what chance alone moves.
- JavaScript and new Python tasks, graded for the first time: 5 of 9 right, 58 of 63 checks, 30 minutes a task. Of the five tasks with JavaScript two were right, of the four Python tasks three. A sixth JavaScript task was right in a run that was cancelled early.
- Six of the seven wrong tasks passed Outpost's own tests; in the seventh those were skipped. Each of the seven failed only one or two checks. In at least one the plan itself had the wrong line; others are slips in the code, such as a CSV line joined by hand without quotes, and a backup script whose clean-up also matched another backup's files.
- Fix rounds changed the task's own tests in 5 of the 17 tasks where writing tests is not the task itself. Whether that hid a fault was not checked.
- The first part was not run again.

**A bigger model as adviser, tried 2026-12-25, not built.** Ten tasks of the set on a cloud machine, one run each: Qwen3.5-4B planned, wrote and fixed the code, Qwen3.6-35B squeezed to 2 bits gave the advice. The tests ran a copy of the planner's, worker's and fixer's prompts outside Outpost, with 2 fix rounds.

| | Right | Checks passed |
| --- | --- | --- |
| No advice | 0 of 10 | 19 of 72 |
| Advice on the plan, before anything is written | 1 of 10 | 25 of 72 (5 tasks better, 1 worse) |
| Bigger model reviews the finished work, small model fixes | 2 of 10 | 21 of 72 (2 better, none worse) |
| Small model reviews its own work, then fixes | 1 of 10 | 20 of 72 (2 better, 1 worse) |

- The advice read well: it named rules of the request that the plan contradicted, and real faults in the code. In several tasks the small model did not carry it out, even with the exact change spelled out.
- The gain is too small to tell from chance: two runs of the same build on the cluster differ by about as much. A review cost 12 minutes on that machine, advice on a plan 11, and either makes every task longer. So Outpost has no advice step in tasks.
- A cluster with a bigger model gets more from making it the planner, which also writes the fixes.
- Both tasks that were one check short were right after the bigger model's review. On the real cluster most wrong tasks are only one or two checks short, so a review of finished work is the way worth trying there, with several runs each way.
- Not even: two of the ten (py-config-merge and data-schema-report) had their own test command fail in the first row because the machine had no `.venv`, which was repaired for the other rows. In js-event-queue no usable file was ever written. An eleventh task, py-intervals, ran out of time and was left out.

**Untested:** Windows and macOS nodes as workers or for grading.

## Why the wrong tasks were wrong (2026-12-26)

All 20 tasks that were wrong in runs 388, 392, 395, 495 and 500 were read again. In about 14 the plan itself carried the fault: the planner had written the logic into the instructions with one wrong detail, and workers and tests copied it (own tests passed in 18 of 20). The rest: weak tests in tests-for-code, a fix round that broke working code, a plan over the length limit. The change made from it scored worse on the cluster (12 of 27 tasks right against 16) and was taken out again; the numbers are in [plans-leave-logic-to-request.md](plans-leave-logic-to-request.md).

The next thing measured: examples written from the request alone, in [check-against-the-request.md](check-against-the-request.md).
