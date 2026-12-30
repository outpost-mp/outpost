---
title: Finished work is checked against the request
status: Being measured (this PR); not in Outpost yet
size: M
manual: A measurement with real models, in testing/task_grade; lab_unit_test.py runs it with a stand-in for the model
---
Local models write a task's tests from its plan. When the plan has a detail wrong, the tests have it wrong too and pass: of 10
wrong tasks on build 651 (15 graded, local planner), 9 passed their own tests, most of them one to three checks short.

The idea: a separate local call sees only the person's request, not the plan or the result, and writes up to six examples of
what must happen. Each quotes the sentence it comes from. A second call drops those the person did not ask for. The rest run
against the finished files. Later, a failed example could allow one fix, kept only when the task's own tests still pass; else
the person gets a note.

**Now it only measures**, in the grading runner (`testing/task_grade/request_check.py`; how to run it is in
[testing/task_grade/README.md](../../testing/task_grade/README.md)). Outpost itself is unchanged: there is no setting and no
code in the binary. It works on the saved files of finished tasks, so the same results can be judged again after a change to
the prompts. It asks only models that are loaded on the cluster, one call at a time through the normal line, and runs the
examples as a job in a node's sandbox. Every example also runs against the task's known right answer: one that fails there is
wrong, so its alarm is false.

**What decides the next step:** how many right results it flags against how many wrong ones it catches for a right reason.
A false alarm on a right result can make the work worse, a missed fault leaves things as they are.

**First trial (2026-12-30), to find faults in the check, not to decide.** The planner model of the cluster squeezed to 2 bits
(Qwen3.6-35B, thinking off) on a cloud machine, with the 10 wrong results of build 651 and the set's right answers for the 5
tasks that were right there. One run each, and the prompts were improved between tasks, so not one even series.

| js-slugify left out | Flags a right result | Catches a wrong one | of these for a right reason |
| --- | --- | --- | --- |
| Failed examples | 1 of 5 | 3 of 9 | 1 |
| Examples that did not run count too | 3 of 5 | 5 of 9 | 2 |
| Without the second call | 2 of 5 | 5 of 9 | 1 |

- It took about 4 minutes more a task there. 73 examples were written and 43 used; 14 of those 43 do not pass on the right answer.
- Caught for a right reason: py-todo-cli (its program printed nothing), go-lru (the package was in the wrong folder), and
  js-slugify, which is graded partly on more than its request says. Missed: faults of one detail, such as a month 2026-13.
- With this model a failed example is wrong more often than right, so it could not be allowed to change anything. The second
  call lets most wrong examples through: it agrees with an expected value it is shown. If the full-size model on the cluster
  does no better, the next thing to try is a second call that is not shown the expected value and has to work it out itself.
- What was learned about the examples themselves is in the prompt and the helpers: a sample in the prompt is copied, the files
  that were sent are written out again, a Go package is loaded from Python, and a loop over no output compares nothing.

**Untested:** the full-size model, with thinking, and results of the cluster that are right (the set's own right answers stood in
for them).
