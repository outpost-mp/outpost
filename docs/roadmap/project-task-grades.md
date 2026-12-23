---
title: Project task grades on real models
status: Built; proven with a real model on one machine, lab cluster runs to follow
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

**Untested:** Windows and macOS nodes as workers or for grading.
