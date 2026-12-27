---
title: Plans say what, the request says how
status: Built; plans measured on a cloud machine, whole tasks being measured; untested on the real cluster
size: S
release: 1.0
checks: tasks.grade
---
A task plan no longer retells the request as steps. Found by reading all 20 tasks that were wrong in five graded runs on the lab cluster ([project-task-grades.md](project-task-grades.md)): in about 14 of them the planner had written the program's logic into a subtask's instructions (numbered steps, a formula, a file pattern, an argument's type, whole functions, the test cases with their expected values), one detail of it was wrong, and the worker copied it. The tests came from the same instructions, so they passed in 18 of the 20.

- **The planner** (`plannerSystem` in `tasks_plan.go`) is told that workers get the request word for word and write the logic from it. Instructions say what a subtask's files are for and which names they share with the others: no steps, formulas, regular expressions, code or test values, and no rule of the request told a second time. A good and a bad example are in the prompt. A file the project already has goes into a subtask only when the request asks to change it.
- **Workers** (`subtaskPromptWith` in `tasks_dispatch.go`) get the request as what the program must do, the plan's assumptions, and the planner's text as notes on which part is theirs; where the two differ on behaviour, the request is right. A test that expects an error is to make everything else valid.
- **Reviews** check a subtask against the request, not against the instructions. **Fix rounds** go by the request when a test and the code disagree, and are told not to make both agree on something nobody asked for.
- Nothing is cut out of a plan by Outpost: a planner that ignores the rule, a plan edited by hand and plans of older tasks work as before.

**Untested:** the real cluster (a graded run there needs the owner's go-ahead), cloud planners, Windows and macOS nodes.
