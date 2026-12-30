---
title: Cleaner Models page with a five bar rating
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
e2e: modelcleanup.py
---
Each model shows five bars for how well it runs on the best online node; pressing them lists every node with the
expected speed and a Load button. The library lost its eight pills per row and three columns; the less used
controls are under ⋯. The controller works the rating out (`cmd/outpost/model_rating.go`) from the fit and the
speed estimates of Pick best. The speeds are estimates except on a node benchmarked with that very model, and have
not been checked against the real cluster.
