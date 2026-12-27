---
title: The web fixes of 2026-12-26 in every browser
status: Built (this PR); untested in real Safari, on a real phone and on the real cluster
size: S
release: 1.0
e2e: again_rest.py, again_chat.py
---
After the 147 fixes of [web-read-again.md](web-read-again.md) all browser scripts were run in Chromium, Firefox and WebKit (Safari's engine), and the change was read once more. Fixed:

- **A storage limit typed as "1,000" was saved as 1 GB.** The comma was taken for a decimal one, and with a limit of 1 GB Outpost removes old models from that node. A comma before three digits is a thousands comma now, in a node's details, in All settings and for several nodes at once; "8,5" is still 8.5.
- **A question about a group or a memory with a question mark in its name broke off inside the name**, such as Delete the group “Done? Not yet”?. The same was fixed before for names in straight quotes only.
- **A file over 1 MB collected with Run command was downloaded as an empty file.** Such a file waits on the node and nothing fetched it. A click now fetches it through the controller (`GET /api/jobs/{id}/file?path=`, admins only), as often as wanted while the node keeps it (30 minutes); after that the dialog says it is gone. (Changed since: the controller copies it at once, see [run-command-files-on-controller.md](run-command-files-on-controller.md).) Found by the second read of the node code.
- The dictation check of `again_chat.py` is left out in WebKit, which has no test microphone.
- `manytabs.py` lost a note now and then: its two tabs shared a draft, so the one that sent first emptied the box of the other while its button was held. It uses two devices now.
