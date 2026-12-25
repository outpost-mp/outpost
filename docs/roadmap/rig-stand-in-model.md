---
title: The test rig downloads no real models
status: Built (this PR)
size: S
e2e: gone.py, chatimages.py
---
A picture sent to a chat makes the controller fetch a vision model, which on a rig with the internet meant 3.2 GB from Hugging Face. `testing/e2e/mock_hf.py` now stands in: every repository of the built-in catalog is served with the tiny test model as each of its files, so the same pick, download and load happen in seconds. Only the test rig changed; a script that starts its own controller has to set `OUTPOST_TEST_HF` itself.
