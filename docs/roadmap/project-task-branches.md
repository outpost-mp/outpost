---
title: A branch, a fresh start and a pull request for each task
status: Built (this PR); real GitHub, the real cluster, Windows and macOS controllers untested
size: L
release: 1.6
e2e: taskbranches.py
---
A project linked to a repository can give each task its own copy of the files (`git_tasks`), so tasks start from the newest base branch, each gets one pull request, and several work at the same time. Before, a project was cloned once and never fetched again, all tasks shared one working branch and so one pull request, and one task ran at a time.

The copy is a locked git worktree of the project's repository with its files in `<task>/repo` and no `.git` file (`taskGit` names both folders), so everything that lists, zips or sends a task's files is unchanged, and nothing a task writes can redirect git. `prepareTree` runs before planning: `makeTree` for a new task, `updateTree` for a follow-up (merges what others pushed and the newest base, or goes on from the base when the pull request was merged, `startOver`). A task holds its own slot instead of the project's (`taskSlot`); `gitMu` keeps fetches, commits and copies of `.git` apart. The project's own files follow the base branch only while they hold no uncommitted or unpushed work and no older task uses them (`parkFiles`, `unpark`). Existing projects are unchanged until the switch is turned on. Also: pull request text from the plan, the request and the test result, and commits with the token's GitHub account as author.

Code: `cmd/outpost/projects_trees.go`, `projects_git.go`, `projects.go`. Not built: removing the files of old finished tasks by itself (each keeps a checkout of the repository until the task is deleted), and pull requests on servers other than github.com.
