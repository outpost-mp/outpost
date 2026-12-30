---
title: A pooled load checks which llama.cpp its model needs
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a pool with a model newer than the pool's settled llama.cpp, and a pool with a machine on a compatible build.
---
Loads on one node have checked which llama.cpp build a model needs
([model-needs-newer-llama.md](model-needs-newer-llama.md)); pools were not asked. A pool usually loads on the settled
build, which is about a week old, so a new kind of model failed there without a clear reason.

Now every node of a pool is checked before anything is copied or started (`buildRefusal`), and the refusal names the
machine and the build. When the pool's build is older than the model needs, the pool stays on a new enough build it has
already (the one it passed on, or all its machines run), else takes the newest release that has files for all of them
and has not failed a trial or a pool (`poolBuildFor`); a build held in Settings is never overridden.
A pool does not stay on, or go back to, an older build that cannot load its model. When only the pictures need the
newer build and it cannot be had, the model loads without them.

Found and left: after a model that needed a newer build, the next load of an ordinary model on the same pool can put
the older build back. When the
newest release fails in the first pool that tries it for such a model, no older new-enough release is tried. Untested: real pools, a real model that needs a newer build.
