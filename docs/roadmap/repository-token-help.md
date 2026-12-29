---
title: Saying what a repository token needs, and replacing one
status: Built (this PR); real GitHub, GitLab and Gitea untested
size: S
release: 1.6
e2e: taskbranches.py
---
Linking a repository asked for "an HTTPS token" without saying what it may do, a token that was wrong or expired could not be replaced anywhere in the web UI, and a refusal showed git's own words. Now the new-project dialog, **Connect a git repository** and the project's settings say which permissions the token needs, with a link to the token page for github.com (permissions filled in), gitlab.com and Codeberg (`gitTokenHelp`). The settings have an **Access token** box, and their Git section sits under the instructions instead of at the bottom. A clone or push the server turns away says why (`gitRefusal`). A task whose work has a pull request offers **Open pull request** first. A project chat stopped by the project's spending cap links to the project's settings, not to Settings. Code: `web/project.js`, `web/thread.js`, `cmd/outpost/projects_git.go`.

`testing/e2e/mock_github.py` is a stand-in GitHub (git over http and the API projects use) for walking this flow on the rig.
