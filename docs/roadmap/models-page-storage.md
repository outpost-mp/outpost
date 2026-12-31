---
title: Shorter, sortable Models page with storage and download speed
status: Built (this PR); untested on the real cluster
size: M
e2e: modellibrary.py
---
The model library shows 25 models a page, one line each, with search, filters and sortable columns. A box above it
shows the space the models take and the disk space free on the controller and each network folder, the total
download speed, and Hugging Face's 30-day download limit warning. Code: `web/models-library.js`,
`cmd/outpost/model_speed.go`. Untested: a real network folder, a real Hugging Face limit warning, Firefox and Safari.
