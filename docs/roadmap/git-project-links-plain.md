---
title: Git projects keep links as plain files
status: Built (this PR); unit tested with a local clone; not run on the real cluster
size: S
release: 1.5
manual: Controller-side file handling with a cloned repository; covered by TestGitCloneKeepsNoLinks, no lab check clones a repository that holds links.
---
From the 2026-12-21 security audit. A cloned repository can contain symbolic links, and the controller read and copied a project's files without asking whether one was a link. Git is now told to write links as plain files (`core.symlinks=false` on every git call, `gitEnv` in `cmd/outpost/projects_git.go`), which is what git does on file systems without links, so it sees no change and commits an untouched one back as a link; a link a task rewrites is committed as an ordinary file (`unlinkEditedLinks`). A repository cloned before this is flattened the same way when the controller loads its project (`flattenRepoLinks`), and the file list every reader starts from (`listRepo`) holds plain files only. Effect for projects: a link checked into the repository arrives on nodes as a small file holding the link's target instead of a copy of what it pointed at; a build that needs the link has to create it.
