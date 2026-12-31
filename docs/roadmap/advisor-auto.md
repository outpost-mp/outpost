---
title: The advisor defaults to Auto
status: Built; untested on the real cluster
size: S
e2e: opinion.py
---
Asked by the owner on 2026-12-30: the advisor (Settings → Models) should default to Auto instead of Off.

- **Auto** takes the strongest other model loaded on the nodes: larger size class first, then another family than the writer's, then more parameters. Never a paid model, a tiny one, or one two size classes below the writer's. No candidate, no button.
- **Off** is now saved as `off`. An empty setting is Auto, so installs that never chose, or chose Off before this change (the two were saved the same way), are on Auto. A chosen model is kept.

Not tried on a real cluster.
