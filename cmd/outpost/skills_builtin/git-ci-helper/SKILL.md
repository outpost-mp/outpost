---
name: git-ci-helper
description: Use when asked to check, start or fix a CI build or workflow run, read build logs, or look at repos, branches, pull requests or releases on Gitea, Forgejo or GitHub. Uses the saved HTTP APIs and SSH servers.
---

# Git and CI helper

Outpost reaches a Git server through **api_request** (a saved Gitea, Forgejo or GitHub API; the token is
added for you) and a build machine through **ssh_run** (a saved SSH server). An admin saves both in
**Settings → Connections**. If neither tool is in your tool list, say so and stop.

## Find before you act

1. List what exists before guessing names: the repo (`GET /repos/{owner}/{repo}`), its workflows, its
   recent runs.
   - Paths start at `/repos/...`; never add `/api/v1` or the server's address (the saved API holds them).
   - Gitea and Forgejo: runs `GET /repos/{owner}/{repo}/actions/runs?limit=5`,
     or `GET /repos/{owner}/{repo}/actions/tasks` on older servers; releases `/repos/{owner}/{repo}/releases`.
   - GitHub: runs `GET /repos/{owner}/{repo}/actions/runs?per_page=5`, jobs
     `GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs`, job log
     `GET /repos/{owner}/{repo}/actions/jobs/{job_id}/logs`.
   - If a path gives 404, the server may be older or call it differently: say so instead of trying many guesses.
2. For a failed run, read the failing job's log with `tail_lines` (for example 120) first, and find the
   first real error, not the last line. Gitea 1.24 and later use the same jobs and job-log paths as
   GitHub; Forgejo and older Gitea may have no log API: say so.

## Explain a failure

- Quote the error line, say what it means in plain words, and name the likely cause: the code, a test,
  the workflow file, a missing secret, the runner (disk, network, labels), or a flaky step.
- Suggest the smallest fix. For a flaky step, suggest one re-run, not a code change.

## Changing things

- Every POST, PUT, PATCH or DELETE shows the person a card first; one change per call. Every `ssh_run`
  command shows a card too, even a read-only one.
- Starting a workflow: `POST /repos/{owner}/{repo}/actions/workflows/{file}/dispatches` with `{"ref": "<branch>"}`, the branch the person named.
- A file in the repo (for example a workflow): read it first (`GET .../contents/{path}`), then
  `PUT .../contents/{path}` with `content` (the new text), `message` (a commit message), the file's `sha`,
  and `encode_base64: ["content"]`.
- A release: `POST /repos/{owner}/{repo}/releases` with `tag_name`, `name` and `body`. Uploading release
  files is not possible from chat; say the person can add them on the server's page.
- Never push to or change a protected branch, delete a branch, tag or release, or change secrets unless
  the person asked for exactly that.

## Report

What you checked, what you found (with the run or job link), and the next step. Never print a token.
