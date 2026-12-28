---
title: Harmless agent commands are no longer refused
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a model that happens to write such a command; unit tests cover the rule (cmd/outpost/tasks_scope_test.go).
---
Found in fix rounds on a real cluster: the check that keeps an agent's commands inside the project (`outsideWorkspace` in
`cmd/outpost/tasks_scope.go`) refused two kinds of harmless command, and each refusal cost a model turn.

- `cd <job folder> && tests`: the model read the folder in an earlier run's output. When the folder belonged to a run of
  the same task, the `cd` is dropped and the rest is checked and run. The folder of any other job is refused, wherever
  the node keeps its data, and so is one the controller has no record of any more (after a restart, or many jobs later).
- `node -e '...'` and `python3 -c '...'` with a `/` that is no path: a division, `<br />`, `s.split("/")`. A path in
  quotes (`readdirSync("/")`) stays refused. In doubt nothing changes: code that can start other programs, output piped
  into a shell or `xargs`, `$(...)`, and quoting the check does not follow all keep the old, stricter rule.
- `sed -i 's/f(a)/f(g(a))/' file`: the check cut the expression at its brackets and took the last `/` for a path. The
  slashes of `s/old/new/` are no longer read as paths when the whole script is such substitutions with plain flags. Scripts
  that write (`w`), run (`e`) or do anything else keep the old rule, and the files given to sed are checked as before.

The check reads commands as `sh` does. On a Windows node `cmd` and PowerShell quote differently, so an odd command could
pass there with a bare `/`; the sandbox is what holds a command, this check only saves a model from exploring.
