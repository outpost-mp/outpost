---
title: Refuse models with case-colliding filenames
status: Built (this PR); untested on real clusters
size: S
e2e: again_models.py
---
A model with two files whose names differ only in capital letters is refused, because on a Mac or Windows one would replace the other. `caseCollision` (`model_check.go`) is asked on upload, when adding from Hugging Face (files of different repo folders land in one folder), for models found on a disk or in a network folder, and before a model already in the library is copied to a node. A node that has the files already keeps loading them.
