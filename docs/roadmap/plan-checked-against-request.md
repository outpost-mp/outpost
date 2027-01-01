---
title: A local planner's plan is compared with the request before the work starts
status: Built (this PR), switched off; not measured with a full model yet
size: M
release: 1.0
checks: tasks.grade
---
In 15 graded tasks planned by Qwen4 35B, all 4 wrong results came from one rule that the plan had misread. Workers, reviewers and tests follow the plan, so nothing after it noticed.

With `plan_check` on (Settings API only, no switch in the web UI while it is measured), `checkPlan` (`tasks_plancheck.go`) asks the planner about one sentence of the request at a time: what it demands, every place of the plan that touches it, a situation that could break it, and the result there by the request and by the plan. A last call for each difference sees both results, without knowing which is the plan's, and judges each of them from the request alone; an answer that settles nothing is asked for once more with the two swapped. What is left is put after the instructions of every worker, reviewer, fixer and later try: the person's own sentence, the example, the right and the wrong result. The plan itself is never changed.

- Only for local planners, never paid. At most 10 minutes; whatever goes wrong, the plan goes on as without the check.
- A plan that the person changes by hand drops the notes.
- Asked about the whole request at once, a small model did not find its own mistake in `go-lru` in four wordings. Asked about the one sentence, it did.
- First figures with that small model (Qwen4 35B at 2 bits): of three saved plans with a known mistake it found two (`go-lru`, `js-slugify`) and missed `sh-backup`. What a plan only leaves unsaid is not counted, because workers read the request too, and the check is told about documentation files and the test command; before that, those were its false alarms.
- With the full Qwen4 35B (Q4, 2027-01-01, 23 plans in 58 minutes) the first look found 11 of 12 known mistakes, but the last call, then one for all differences, kept only 8: it explained `go-lru` and `sh-backup` correctly and then picked the wrong one of four words. Now each result is judged by itself, after a few words on what it does. Of the 10 differences kept on right plans, most are true or harmless; what does harm is only a wrong "Right".
- **Decide with figures:** the saved plans in `testing/task_grade/plan_cases.json` ("Measuring the plan check" in `testing/task_grade/README.md`), then the 15 graded tasks with the check on and off. It becomes the default only if it finds clearly more mistakes than it raises false alarms.

Also here, always on: later tries of a failed task were told that the planner's own choices were "Settled with the user". Nobody had asked the user, so a wrong choice came back in every try. They are now called what they are, and the user's words come first.
