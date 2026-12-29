---
title: Always allow for merging and starting workflows in project chat
status: Built (this PR); tested against stand-in servers only, not a real model or server
size: S
release: 1.0
manual: Go tests (projects_always_test.go); a real model and server need a hand check
---
The merge and start cards offer *Always allow*, per project: merging green pull requests into one branch, or starting one
workflow file as it is with the same inputs. The card is skipped only when the owner's whole message, typed in the web UI, is such an order, once per message.
Grants are listed and removed in Project settings. Code: `projects_always.go`.
