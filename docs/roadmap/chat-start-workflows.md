---
title: Start and follow workflows from project chat
status: Built (this PR); tested against stand-in servers only, not a real Gitea, Forgejo or GitHub
size: M
release: 1.0
manual: Go tests play the servers' part (projects_workflow_test.go); real servers and tokens need a hand check
---
A project chat can list a repository's workflows, say how runs ended and start one with inputs on a chosen branch, on the
project's own GitHub repository and on a second server (a saved HTTP API picked in Project settings, Gitea or Forgejo for
example). Starting always shows a card, offers *Always allow* per project (see chat-always-allow) and is offered only on a message the owner typed. The second
server's results on a pull request's commit show beside the host's checks, and a failing one is not green.
Code: `projects_ci_server.go`, `projects_workflow_chat.go`, `web/ciserver.js`.
