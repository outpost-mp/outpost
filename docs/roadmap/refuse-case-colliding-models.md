---
title: Refuse models with case-colliding filenames
status: Built (this PR); untested on real clusters
size: S
e2e: again_models.py
---
`hasCaseCollision` now rejects model files whose names differ only in capitalization, preventing silent overwrites on macOS. It runs on upload, share scan, and found-model adoption. The e2e test verifies the rejection.
