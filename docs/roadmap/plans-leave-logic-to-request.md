---
title: Plans say what, the request says how
status: Dropped; tried and taken out again after the lab cluster scored worse with it
size: S
release: 1.0
checks: tasks.grade
---
**Taken out again on 2026-12-27 (numbers at the end).** What was tried: a task plan no longer retells the request as steps. Found by reading all 20 tasks that were wrong in five graded runs on the lab cluster ([project-task-grades.md](project-task-grades.md)): in about 14 of them the planner had written the program's logic into a subtask's instructions (numbered steps, a formula, a file pattern, an argument's type, whole functions, the test cases with their expected values), one detail of it was wrong, and the worker copied it. The tests came from the same instructions, so they passed in 18 of the 20.

- **The planner** (`plannerSystem` in `tasks_plan.go`) is told that workers get the request word for word and write the logic from it. Instructions say what a subtask's files are for and which names they share with the others: no steps, formulas, regular expressions, code or test values, and no rule of the request told a second time. A good and a bad example are in the prompt. A file the project already has goes into a subtask only when the request asks to change it.
- **Workers** (`subtaskPromptWith` in `tasks_dispatch.go`) get the request as what the program must do, the plan's assumptions, and the planner's text as notes on which part is theirs; where the two differ on behaviour, the request is right. A test that expects an error is to make everything else valid.
- **Reviews** check a subtask against the request, not against the instructions. **Fix rounds** go by the request when a test and the code disagree, and are told not to make both agree on something nobody asked for.
- Nothing is cut out of a plan by Outpost: a planner that ignores the rule, a plan edited by hand and plans of older tasks work as before.

**Measured, 2026-12-27, on a cloud machine (4 cores, no GPU, 2-bit models: Qwen3.6-35B-A3B planning, Qwen3-Coder-30B working), one run each way, 40 minutes a task:**

| Task | Old plan | New plan | Old result | New result |
| --- | --- | --- | --- | --- |
| data-schema-report | 4,604 chars, 22 min | 1,195 chars, 11 min | right, 5 of 5 | out of time, 2 of 5 |
| feature-go-export | 1,208, 12 min | 937, 18 min | wrong, 5 of 6 | right, 6 of 6 |
| go-lru | 1,689, 6 min | 782, 8 min | out of time, 0 of 7 | right, 7 of 7 |
| go-roman | 3,483, 12 min | 1,202, 15 min | out of time, 3 of 6 | wrong, 3 of 6 |
| py-calculator | 4,704, 18 min | 1,224, 9 min | right, 9 of 9 | out of time, 2 of 9 |
| sh-backup | 2,352, 17 min | 127, 5 min | wrong, 4 of 7 | wrong, 6 of 7 |
| py-config-merge | no plan in 40 min | 1,453, 14 min | not run | not run |
| py-dice | no plan in 40 min | 1,305, 13 min | not run | not run |

Both ways: 2 of 6 right and 26 of 40 checks. So whole tasks show **no gain here**, and one run each way cannot show a small one: five of the twelve runs ended at the time limit, which on this slow machine decides more than the plan does. What the plans show: instructions are a third as long on average, and the two tasks without an old plan failed because the old plan carried a regular expression or code that broke the plan's JSON, and the second, shape-held attempt did not finish. A graded run on the real cluster, three runs each way, is what can decide whether this helps.

**Untested:** the real cluster (a graded run there needs the owner's go-ahead), cloud planners, Windows and macOS nodes.

**Measured on the lab cluster, 2026-12-27, build 1.6.7-dev.636, one run per task list** (runs 657, 661, 665 against runs 392, 500, 495 on dev.391 and dev.493):

| Tasks | Right, with the change | Right, before | Checks, with | Checks, before |
| --- | --- | --- | --- | --- |
| Part 1 | 6 of 9 | 5 of 9 | 57 of 61 | 57 of 61 |
| Part 2 | 3 of 9 | 6 of 9 | 64 of 73 | 69 of 73 |
| JS and new Python | 3 of 9 | 5 of 9 | 55 of 63 | 58 of 63 |
| Together | 12 of 27 | 16 of 27 | 176 of 197 | 184 of 197 |

One task went from wrong to right (go-lru) and five from right to wrong (data-schema-report, py-todo-cli, py-dice, py-config-merge, py-yaml-convert); nearly every miss still had Outpost's own tests passing. Other changes landed between those builds, so this does not prove the prompt change caused the drop, but nothing measured anywhere shows a gain, so the prompts were put back. The reading of the 20 wrong tasks stands; this way of acting on it does not help. If it is tried again: change one thing at a time (for example only the rule for fix rounds, or only showing workers the plan's assumptions) and grade each with three runs on the same build.
