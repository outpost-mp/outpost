# Task grades: real project tasks, checked by hidden tests

32 requests of the kind people make ("add tags to this notes app", "find the race in this Go code", "a backup script"), run
through a real Outpost from request to download and graded by checks the models never see. It answers two questions: how much
of this can the models on this cluster do, and did a change to planning, fixing or a prompt make it better or worse. No Claude
key is needed.

```sh
python3 testing/grade_tasks.py list
python3 testing/grade_tasks.py run --tasks py-dice,js-csv --out before.jsonl    # needs OUTPOST_LAB_URL, _TOKEN, _FINGERPRINT
python3 testing/grade_tasks.py report before.jsonl after.jsonl
```

A run goes on where it stopped when started again with the same `--out`. In the lab it is the features tier `tasks`
(see [../LAB.md](../LAB.md)). `--keep DIR` saves each task as Outpost stored it, and its files. Commands must be allowed on one Linux
or macOS node with Python; a task whose tools are on no such node is "not scored".

**Without a cluster:** `rig.sh up MODEL.gguf LLAMA.tar.gz` starts a controller and a node with a real model on this machine
(a 30B mixture-of-experts model writes about 12 tokens a second on 4 server cores, 5 to 20 minutes a task).

Only a graded task is deleted. One that could not be graded (no result, no node for the checks, a stopped run) is kept in
Outpost, because it may have cost money: the output names it, and you delete it by hand. A controller that stops answering is
waited for, up to 6 hours.

## The check against the request (measured only)

`request_check.py` measures a check that Outpost does not have: a loaded local model sees only the request and writes a few
examples of what must happen, a second call drops those the person did not ask for, and the rest run against the finished
files. No result, file or task changes. Off unless asked for:

```sh
python3 testing/grade_tasks.py run --tasks go-lru,py-dice --keep DIR --request-check    # after each task is scored
python3 testing/grade_tasks.py request-check DIR                                        # tasks saved earlier with --keep
python3 testing/grade_tasks.py request-check-report DIR/request-checks.jsonl
```

Every example also runs against the set's right answer, so the report says which alarms were true. The figure that decides
whether the check is worth building in: how many right results it flags against how many wrong ones it catches for a right
reason. A run adds its lines to the file, so several runs of the same tasks count together, apart for each model. Why and what came out:
[../../docs/roadmap/check-against-the-request.md](../../docs/roadmap/check-against-the-request.md).

## Measuring the plan check

The plan check (`plan_check` in the settings, off) compares a local planner's plan with the request before the work starts
(`cmd/outpost/tasks_plancheck.go`). `plan_cases.json` holds 23 saved plans for the tasks here: 12 with a known mistake and 11 without one
that we know of. `TestMeasurePlanCheck` runs the check on them with a real model, through Outpost's own API or any llama-server, and builds nothing:

```sh
OUTPOST_PLAN_CHECK_URL=https://controller.example.local:8443/v1/chat/completions OUTPOST_PLAN_CHECK_MODEL=MODEL \
OUTPOST_PLAN_CHECK_CASES=$PWD/testing/task_grade/plan_cases.json OUTPOST_PLAN_CHECK_LOG=/tmp/plan-check.log \
go test ./cmd/outpost -run TestMeasurePlanCheck -v -count=1 -timeout 4h
```

`OUTPOST_PLAN_CHECK_ONLY=name,name` takes some of them. It uses `OUTPOST_LAB_TOKEN` and `OUTPOST_LAB_FINGERPRINT` as `grade_tasks.py` does.
`OUTPOST_PLAN_CHECK_FOUND=FILE`, the output of an earlier run, skips the
first calls and decides about that run's differences again: a few minutes instead of an hour, to see how steady the last calls are.
Each `CASE` line says whether the plan is `wrong`, how many differences the first calls `found`, how many the blind last calls `kept`, and whether
the known mistake is among them (`hit`). Read every kept difference of a right plan: it is a false alarm, or a mistake nobody had noticed.

## What a result means

| Class | Meaning |
| --- | --- |
| right | every hidden check passed |
| wrong, own tests pass | Outpost called it done and its tests passed, but a check failed: the worst kind, the user is misled |
| wrong, own tests fail | done, with the notice that tests still fail |
| wrong, not tested | done, no tests were run |
| not finished / no plan / too slow | the task failed / no usable plan / over `--minutes` (checks still run on what is there) |
| not scored | the cluster was lost or lacked a tool: says nothing about the models |

Local models do not answer the same way twice, so one task that flips is noise. Compare whole runs, or run a few tasks several times.

## Adding a task

One file `tasks/<id>.task`: header lines (`lang`, `kind`: new, vague, fix, change, tests, docs or followup, `level`: easy,
normal or hard, `needs`: tools beside Python), then sections that start with `=== `:

- `=== prompt`, the request; `=== followup`, a message sent when the round before is done (any number).
- `=== seed PATH`, a file the project starts with.
- `=== solution PATH`, a file of a right answer (`=== solution -PATH`: a right answer deletes it).
- `=== check`, Python with one `@case("name")` function per check. Helpers are in `kit.py`: `run`, `py`, `js`, `gotest`, `gorun`,
  `read`, `write`, `exists`, `files`. Each case gets a fresh copy of the project.

Check only what the request states: name in it every file, function and output format the checks rely on.
`python3 testing/task_grade/selftest.py <id>` must pass: the solution passes every check and the starting files fail at least one.
