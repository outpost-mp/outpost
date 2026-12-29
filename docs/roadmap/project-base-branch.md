---
title: A base branch for a project's repository
status: Built (this PR); real GitHub untested
size: S
release: 1.6
e2e: projectnew.py
---
A project linked to a repository has a base branch: the branch a new working branch is made from and pull requests go to. Before, it was always the remote's default branch, so a repository whose work goes to `dev` got pull requests to `main`. **New project**, **Connect a git repository** and the project's settings have a **Base branch** box; empty means the default branch, as before, and existing projects keep the one they have (`git_base`). `cloneProject` checks the name against the clone. A change in the settings (`findBase`, owner only) looks the name up on the remote before anything is saved, and `moveToBase` starts the working branch again from the new base only when nothing can be lost: no task holds the project, nothing is uncommitted, the remote has no such branch and it has no commits of its own. Code: `cmd/outpost/projects_git.go`, `projects.go`.
