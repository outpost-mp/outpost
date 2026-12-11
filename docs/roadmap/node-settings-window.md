---
title: Node details panel and All settings window
status: Built (this PR); untested on the real cluster and real phones
size: M
e2e: nodesettings.py
---
The node details panel on the Nodes page is short now: live numbers and the model, three quick settings (Model
control, Allow commands, Pause), the settings changed from the defaults with Edit and Reset, the storage bar and
an **All settings…** button. The window holds every node setting in six sections (Model, Power and hours,
Commands, Storage, Engine with vLLM and an attached server, Identity) as cards in two columns, with a search box
over names and help text, an All / Changed switch, ‹ › to step through nodes, and a full-screen layout on phones.
It has an address, `#/nodes/<id>/settings?focus=<setting or section>`, so other pages can link to one setting
(a chat's Run code alert links to `?focus=exec`). Code: `web/nodesettings.js` (rows, panel, window, address),
`nodeCard(n, simple)` in `web/nodes.js`. No new routes: every change uses the existing node routes. Design: Mark
picked a mix of options E, C and D from the redesign mockups (2026-12-11); the cluster-wide settings table (D)
follows in its own PR. Untested: real phones, Firefox and Safari, the real cluster.
