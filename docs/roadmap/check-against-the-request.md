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
