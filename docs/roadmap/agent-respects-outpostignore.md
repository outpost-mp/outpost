---
title: "The task agent is kept from files that .outpostignore hides"
status: Built (this PR); untested on the real cluster
size: S
manual: With a real model, put a file under `secrets/`, name it in a failing test, and see in Activity that the agent is told it is hidden; `TestAnAgentIsKeptFromHiddenFiles` covers the tools.
---
`.outpostignore` kept files out of the planner's and the workers' prompts, but the agent that fixes tests, investigates or works alone could list, search, read and change them, and with a paid planner their text went to the cloud. Found while reading the controller ([the third set](controller-read-plans-web-skills-files.md)).

- `list_files`, `search`, `read_file`, `edit_file`, `write_file`, `append_file` and `browse` now refuse a hidden file or folder, also through `..` or a link in the project, and also when this change deleted the file. The answer says that the file is hidden, not missing, so that the agent does not write it anew. Lists leave hidden files out and say how many there are.
- `run` refuses commands that only show a file (`cat`, `head`, `grep` and the like) when they name a hidden one (not after a command that may have built it). Other commands may use hidden files, as builds and tests need them.
- `browse` opens files only, no longer folders: the browser listed those, with links to what is hidden. When a page leads on to a hidden file, its text is not shown.
- The agent and the single-request fix cannot write hidden files, nor `.outpostignore` itself.

Code: `agent_hidden.go`, called from `agent.go`, `agent_browse.go` and `tasks_fix.go`. Guide: `docs/using-tasks.md`.

A fresh review of the first version found ways around it (`../repo/file` with a rule that names a whole path, a link to a hidden folder, a folder or a link opened in the browser) and ordinary commands that were refused, such as `grep -rn foo . | grep -v vendor`. All are fixed and tested.

## Found and left

- What a program or a test prints from a hidden file still reaches the model, for example `grep -r . .` or a test that prints its settings. The guide says so. Taking hidden files out of the copy that commands run on would break builds.
- A preview command that serves the whole project folder over http serves hidden files too, and `browse` shows them.
- A plan that names a hidden file in a subtask still shows its text to the worker that changes it, and a plan can still write a new `.outpostignore`. A person approves the plan, or a schedule does.
- An agent can no longer fix a fault in a hidden folder such as `vendor/`. It says so in its answer.
- When the agent writes a Go file, the error about a wrong package can name the package of a hidden file beside it.
- On a Mac used as the controller, a name typed in other upper and lower case letters is not recognised as hidden.
