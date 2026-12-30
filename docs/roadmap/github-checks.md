---
title: GitHub does the llama.cpp watch, gosec and the secret scan
status: Built (this PR); the scripts were run by hand, the workflows have not run on GitHub yet
size: S
manual: CI and scheduled workflows, not part of the program; there is nothing to check on a cluster or in the browser.
---
Three checks that a person or a paid model did before now run on GitHub.

- **llama.cpp watch** (`.github/workflows/llama-watch.yml`, `.github/llama-watch.sh`, Thursdays): opens one issue, once, when llama.cpp's prefill node (pull request 27058, or `--prefill-node` in the server README) lands or that pull request is closed unmerged, when the README's router section does not say "experimental" (true already when this was written, so the first run opens it), and when the router eviction fix (pull request 34181) is merged. It reads states and words only: maturity, benchmarks, maintainers' comments and a replacement under another name still need a person.
- **gosec** (CI job `gosec`, `.github/gosec-new.sh`): findings on the lines a change adds, shown as warnings on a green job (red only when gosec did not run). G104, G115, G301, G302, G304 and G306 are left out.
- **Secrets** (CI job `secrets`, `.github/secret-scan.sh`): gitleaks over the whole history; the made-up test values and the public release key are listed one by one in `.gitleaks.toml`. It found nothing else in 1,298 commits.

Both CI jobs are informational (`continue-on-error`): the nightly promotion does not wait for them. Scheduled workflows run from `main`, so the watch starts once this is promoted.
