# Work on your own repository in Outpost

Link a git repository to a project, ask for changes in plain words, and get a pull request for each one. Your nodes
write the code and run your tests; you merge what you like. This page goes from nothing to a
merged change. It assumes a working cluster ([Getting started](getting-started.md)).

## Before you start

1. **git on the controller.** On Debian or Ubuntu: `sudo apt install git`.
2. **A node that may run commands.** Tests run on a node: **Nodes**, click it, turn on **Allow commands**.
3. **A planner.** A model on a node works; Claude or OpenRouter plans better and costs money
   ([cloud planners](chat-and-api.md)). Set a [spending cap](using-tasks.md#a-projects-spending-cap) if you use one.

## 1. Make the token

Outpost signs in to your git server with a token you make there. It is stored encrypted on the controller, is never
sent to a node, and goes only to the server your repository is on.

| Server | Where | What the token needs |
| --- | --- | --- |
| github.com | Settings, Developer settings, Fine-grained tokens. Choose **Only select repositories** | *Contents* and *Pull requests*: read and write. *Actions* and *Commit statuses*: read (*Actions* read and write to start workflows from the project chat) |
| GitLab | User settings, Access tokens | the `api` and `write_repository` scopes; your role in the project must be Developer or higher |
| Gitea, Forgejo, Codeberg | Settings, Applications | `write:repository`; also `read:user` for commits in your name |
| GitHub Enterprise Server | Developer settings | *Contents* and *Pull requests*: read and write |

The box where you paste the token says the same, and for github.com, gitlab.com and Codeberg it links to the right
page (the github.com link fills the permissions in). Other git servers work too, without pull requests: see
[which git servers](using-tasks.md#git-servers).

GitHub can refuse a task's push over a workflow file the task never touched, because the base branch changed that file
after the task started. Outpost then merges the newest base branch into the task's branch, runs the tests again and
pushes once more; the task's log says so. If the merge conflicts, the tests fail or cannot run, or the second push is
refused, the task still counts as finished, its commit stays as it was, and the log says what you can do. A task that
changed a workflow file itself is not retried: download the result and push it with your own sign-in. The token does
not need more rights for any of this.

## 2. Make the project

**Projects**, **＋ New project**, then **Work on a git repository…**.

- **Name**, and under *What do you want to work on?* a line or two that every task should know ("Python 3.9, keep the
  standard library only"). An `OUTPOST.md`, `AGENTS.md` or `CLAUDE.md` in the repository is read too.
  Its Claude Code skills (`.claude/skills`) are used [after you approve them](using-tasks.md#repository-skills).
- **Repository address**, such as `https://github.com/you/project.git`, and the **access token**.
- **Base branch**: where work starts from and where pull requests go. Empty means the default branch. If your work
  goes to `dev` first, say `dev`.
- **Test command** and **setup command**: see the next section. You can add them later.
- Pasting a token ticks the three boxes below: push, open a pull request, and give each task its own branch. Keep
  them ticked unless you have a reason.

**Create project** clones the repository. If the address or token is wrong, the message says which, and nothing is made.

## 3. Choose the test command

The test command is what a node runs after writing the code. If it fails, the planner gets the output and fixes the
code, a few rounds at most. It is the most useful setting you have: without a good one, "done" only means the files
were written.

Use what you would type in a fresh copy of the repository to know that nothing broke. It passes when it exits with 0.

| Project | Setup command | Test command |
| --- | --- | --- |
| Go | `go mod download` | `go vet ./... && go test ./...` |
| Python, pytest | `pip install -r requirements.txt pytest` | `python3 -m pytest -q` |
| Python, unittest | | `python3 -m unittest discover -s tests` |
| Node | `npm ci` | `npm test` |
| Rust | `cargo fetch` | `cargo test` |
| Make | | `make test` |

In the project's **Settings**, under **Checks**, a line under the test command says what the repository's files suggest; **Use it** fills it in.

- The **setup command** runs first and may use the network when it calls a package installer. Tests often run without
  network, so fetch everything in setup.
- Left empty, the planner picks a test command for each task, which is a guess.
- A node has to have the language: **Nodes** shows what each one found. See
  [agent mode](using-tasks.md#agent-mode) for what a command on a node may and may not do.
- A format or lint check has its own box there too.

## 4. Ask for work

Open the project and say what you want in the box at the bottom. This is the **project chat**: it answers quick
questions itself and gives anything longer, every task included, to a **thread** of its own, then tells you what came
of it.

- A question, such as "where is the export button handled?", gets an answer. Paste a screenshot to show what you mean.
- A request for a change, such as "fix the export button on Safari", becomes a task in a thread, and its plan **starts
  by itself**; **Stop** ends it. It waits for your **Approve and start** instead when the planner has a question, when
  the plan deletes or renames files or changes one you said to leave alone, when you still owe an answer to a question about it, or when the work read text from outside.
  [More on when it waits](using-tasks.md#projects-attachments-and-git).
- To read the plan before anything is built, ask for one ("plan the export page", "don't build it yet"), or send the
  request with **＋ → Start as a task**.

Start as many tasks as you like. With a branch for each task they work side by side, each on a fresh copy of the newest
base branch, and none sees another's work. Work that builds on a task belongs in that task as a follow-up, or in a new
task after its pull request is merged.

Click a thread to open it beside the project chat. The **Threads** panel shows what needs you, what is working and what is done.

## 5. Read the result and merge

A finished task says whether the tests passed and offers **Open pull request**, **Show changes** (the diff) and the
files as a zip. To change something, write it in the task's own box: the follow-up lands on the same pull request.

On GitHub, GitLab, Gitea and Forgejo, Outpost then watches the pull request's checks. When one fails it reads the log
(or, on some servers, only the check's name) and tries a fix, up to 10 times per request. When the pull request conflicts
with its base branch, Outpost solves that the same way ([how](using-tasks.md#conflicts)).
With **Merge it when its checks are green** ticked in the project's settings, it then reviews the pull request, fixes what it finds, merges it by itself,
watches the checks of the base branch, and repairs what its change broke there ([what that covers](using-tasks.md#merge-by-itself)).

When the git server does not answer or has a fault of its own (a 5xx error), Outpost tries the push, the pull request and the
merge again by itself for a few minutes, and first looks whether the try before went through after all. What still fails then has
a **Try again** button in the task's thread, and the task's next request tries it too.

If a request left most of a file gone without saying it would, the task says so first and nothing is pushed until you
press **Commit it anyway** (or **Undo this request**).

In the project chat you can ask "is it green?" and say "merge #12". A card shows the pull request, the target branch and
the checks, and nothing is merged until you press **Merge** (or a choice on a question card that says what it
merges). If you pressed **Always allow** on such a card once, a plain order such as "merge #12" then merges green
pull requests into that branch without a card. This needs the project's owner and a model that can call
tools. Merging on the server works as always. The same chat can list the repository's workflows and start
one, also with a card first ([start the checks](using-tasks.md#projects-attachments-and-git)).

## When something goes wrong

| You see | What to do |
| --- | --- |
| *The server did not accept the token* | The token is incomplete, expired or revoked. Make a new one and save it under the project's **Settings**, **Repository** (**Replace…**, then **Save**) |
| *The token is not allowed to do this*, or *the push failed* | It can read but not write. Give it *Contents* write, then ask for a follow-up: the waiting commit is pushed with it |
| *There is no repository at that address* | Check the address, and that the token was given this repository |
| *Pull request: … answered 403* | The token lacks *Pull requests* write. The branch is pushed; fix the token or open the pull request yourself |
| *GitHub would not show the checks* | Give the token *Actions* and *Commit statuses* read |
| *Finished with failing tests* | Open **Last test output**. A missing program or package belongs in the setup command; then reply with what is wrong |
| Tests are skipped | No node allows commands. Turn it on, then press **Run the tests** on the finished task |
| *Paused at the project's monthly cap* | Raise it in the project's **Settings**, **Models & spending**, or finish with a model on a node |
| A pull request has conflicts | Another change touched the same lines. Outpost solves this itself; with a paid planner and a finished watch, press **Try again** in the task ([how](using-tasks.md#conflicts)). If it cannot, the thread says why: merge the base branch into the task's branch by hand |

Outpost never force-pushes. Commits others push to a task's branch are kept and merged in.

## What it does not do yet

GitHub Enterprise Server gets pull requests but no checks or merging from the chat. Listing and starting workflows works
with GitHub Actions (and a second server for mirrors). Real GitLab, Gitea and GitHub Enterprise servers have only been
tried against stand-ins. See [which git servers](using-tasks.md#git-servers) and [known limits](known-limits.md).
