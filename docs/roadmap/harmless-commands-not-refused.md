---
title: Harmless agent commands are no longer refused
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a model that happens to write such a command; unit tests cover the rule (cmd/outpost/tasks_scope_test.go).
---
Found in fix rounds on a real cluster: the check that keeps an agent's commands inside the project (`outsideWorkspace` in
`cmd/outpost/tasks_scope.go`) refused two kinds of harmless command, and each refusal cost a model turn.

- `cd <job folder> && tests`: the model read the folder in an earlier run's output. When the folder belonged to a run of
  the same task, the `cd` is dropped and the rest is checked and run. The folder of any other job stays refused, and so
  does a folder the controller no longer has a record of (after a restart, or many jobs later).
- `node -e '...'` and `python3 -c '...'` with a `/` that is no path: a division, `<br />`, `s.split("/")`. A path in
  quotes (`readdirSync("/")`) stays refused, and so does every `/` in code that can start other programs.
