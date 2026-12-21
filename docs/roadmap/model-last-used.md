---
title: Models "Last used" and a cluster-wide clean-up with a preview
status: Built; untested on the real cluster
size: M
e2e: modelcleanup.py
---
Survey 2026-12b idea 5, approved by Mark 2026-12-21 ("the current cleanup button already does most of this, but only on a per-node basis? build it"). The controller records when each model, and each node's copy, was last loaded (from heartbeats) in `model_use.json` (`model_use.go`, saved every 5 minutes; tracking starts when this version first runs and a model with no record counts as used then). Models library gets a Last used column. **Clean up…** (`web/model-cleanup.js`, `GET /api/model-cleanup?days=7|14|30|90`, admin only) lists per place the copies not loaded for that long that can be fetched again, and deletes the ticked ones through the existing routes (a node's `models/cleanup`, a model's `unstore`). Never listed: pinned, loaded or set-to-load models, and copies that may be the only one (uploads, URL downloads, found on a disk, network folders). Offline nodes are left out. Interrupted downloads stay in the per-node dialog. Untested on the real cluster; the dialog's filled-in look was checked with made-up data.
