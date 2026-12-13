---
title: A node no longer hashes every model again after each update
status: Built (this PR); the cause was read from the code, the lab logs for it were still being collected
size: S
release: 1.5
manual: needs a node with a large model across two real updates; TestVerifyModelSkipsUnchangedFilesAcrossVersions covers the rule
---
Found on the lab on 2026-12-12: after an update node02 took over six minutes to start its 18 GB model, and a pooled load of a 4.7 GB model waited four and a half minutes with nothing in `node.log`. `verifyModel` in `node_verify.go` hashed a model before its first load whenever the Outpost version had changed, and a load also waited behind the background pass hashing another model (one lock). On a node that follows every `dev` build that is many times a day. Now a model whose files have the same size and modification time as at its last check is not hashed again for 7 days (`verifyEvery`), whatever the version; the record is a second file beside the first, `.verified-at.json` in the models folder. The quick test runs before the lock, so a load of a fresh model never waits behind the background pass, and `node.log` gets a line when a load does wait for a check. A model with no record yet (every model on the first update to this build) is hashed once more. The weekly check still finds a file that rots on disk without its size or time changing, only later than before: at most 7 days, not at the next update.
