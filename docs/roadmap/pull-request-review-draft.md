---
title: Review this pull request (draft only, posted on a click)
status: Built (this PR); real GitHub and real planner models untested
size: M
release: 1.0
e2e: prreview.py
---
Survey rank 8. In a GitHub project's settings the owner pastes a pull request address from the project's own repository; the controller fetches the PR and diff (`fetchPR`), the project's planner writes a draft review (`projectComplete`, shared with "Draft from the files": extracted into `cmd/outpost/project_call.go`), and the draft is shown in an editable box. Nothing is stored. Posting is a second, confirmed click that sends one issue comment with the project's token. No new token storage: it reuses the encrypted git token (owner-only, like pushes and pull requests). Guards: owner only (route needs `owner`), the address must be in the project's own repository so the token never goes elsewhere, the PR text sits inside an "untrusted" fence in the prompt and no tools run, one draft per project at a time, diff read capped at 1.5 MB, comment capped at 60,000 characters, posts go to `audit.log`. Code: `cmd/outpost/pr_review.go` (+ test), `web/project.js`. Untested: real GitHub (stub only), real local-model review quality, fine-grained token permissions for commenting.
