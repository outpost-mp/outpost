---
title: Branch cleanup leaves a reused branch alone
status: Built (this PR); tried against a local repository, not yet seen on GitHub
size: S
manual: A GitHub workflow; no lab check or e2e script can run it
---
`.github/workflows/cleanup-branches.yml` can run late, after a branch name has been reused for new work, and then deleted
the new work's branch. It now deletes a branch only while it still points at the merged commit, with a push lease so that
a branch that moves in between is kept too. The run by hand follows the same rule.
