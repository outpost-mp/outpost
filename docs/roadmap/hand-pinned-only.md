---
title: Only hand-pinned models are protected from clean-up
status: Built (this PR); untested on real nodes
size: S
release: 1.5
manual: Unit tests cover loading and pinning; a node really removing an unpinned model to make room was not run on the real cluster.
---
Owner's decision, 2026-12-10. Pinning first shipped with every model added by hand pinned, and every record from before pinning loaded as pinned, so the automatic make-room clean-up on a node had nothing it could remove in an existing library.

Now only a person pins: the **Pin** button (`handlePinModel`) or adopting files found on a disk (which may be the only copy). Such a pin records when it was made (`ModelRec.PinnedAt`, `pinned_at` in `model.json`). At start, a record that says pinned without `pinned_at` was pinned by the old rule and loads as unpinned (`loadModels` in `cmd/outpost/controller_models.go`). Models added from the catalog, Hugging Face, a web address or an upload are no longer pinned.

Clean-up order on a node is unchanged: copies of unpinned models it is not using, least recently used first, then the oldest encrypted chat caches (`node_reclaim.go`, `node_kvcache.go`).

A hand pin made with a build from the one day between the two changes has no `pinned_at` and is dropped too; pin it again. Test: `TestOnlyHandPinnedRecordsLoadPinned`.
