---
title: No project uses the controller account's git keys
status: Built (this PR); real GitHub and Gitea remotes over SSH and HTTPS untested
size: S
release: 1.0
manual: Needs real git remotes; covered by TestGitEnvNoProjectGetsAccountIdentity
---
Fable review T1-1, owner approved 2026-12-05 ("build 1-4"). The admin exception from #402 is gone: git calls for every project, admins' included, run with an allow-listed environment, `HOME` inside the project folder, no global git config, no credential helper and no SSH agent or default identity. A project needs its own token or SSH key pasted into it. Projects that relied on the account's own SSH key stop working until one is added. Code: `gitEnv` in `cmd/outpost/projects_git.go`. Docs: using-tasks.md git section.
