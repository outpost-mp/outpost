---
title: Model fallbacks per role
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs a model that really fails to load (out of memory on a real GPU); unit tests cover the fallback order with a stub loader
---
Survey item C12. Coding, General and Vision roles on the Ready models card take an ordered list of up to 3 fallback models (`RoleCfg.Fallbacks`, `placement.go`). When the role's model (pinned or Auto) cannot be placed on any node or fails to load, `fillLineup` and chat's model switch (`chatSwitch`, `planFallback`, `loadFallbackAfter` in `chat_switch.go`) try the fallbacks in order; chat now also tries a pinned role model first, with the best fit as the last resort. Fallbacks only go ahead without a prompt (on disk, or a download under the automatic limit). The answer's note and the placement log say when a fallback was used and why. A loaded fallback counts as serving the role (state `fallback`), including for Sleep when idle. Embeddings and Images take none. The OpenAI-compatible API is not changed: a request naming a model still gets that model or an error. Untested on the real cluster, Windows and macOS.
