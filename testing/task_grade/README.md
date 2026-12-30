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
