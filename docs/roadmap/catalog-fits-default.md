---
title: Suggested models open on "Fits my nodes"
status: Built (this PR); the browser view was not run against a real cluster
size: S
manual: A default of the Suggested tab filter in the web UI; no mockup was made (one default changes, no layout does). Needs a look with real nodes online and with none.
---
Mark's ask (2026-12-21): keep every model in the built-in catalog, but show by default only the ones usable on the cluster. The Suggested tab (`web/models.js`, `renderModels`) now starts on the **Fits my nodes** filter instead of **All**; **All** is one click. With no node online there is nothing to size against, so the list shows everything instead of an empty page, and a cluster where nothing fits says so and points to **All**. The catalog and its order are unchanged.
