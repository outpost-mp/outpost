---
title: Firefox walk of the whole web UI, Dec 23
status: Built (this PR); Firefox and Chromium on the e2e rig; untested on a real phone and the real cluster
size: S
e2e: webfixes3.py, tightfit.py, addnode.py, mcpprogram.py, chatthink.py
---
Every browser script run in Firefox, and every page, Settings section and main dialog compared box by box with Chromium at 1280, 900 and 390 px. The layouts match; what was wrong:

**Only in Firefox:** a reload put back what every menu, tick box and field held before it, without telling the page. The job list on Nodes then said "failed" above all jobs, and options picked in a dialog (Load model's extra arguments, for one) came back unseen. `guard.js` now starts every field as the page has it; drafts and settings are kept on purpose elsewhere.

**In every browser:** on a phone, pressing Back right after Forward could go one page too far when a page had been picked in the menu; tick boxes, radio buttons and sliders stayed blue whatever color the cluster has; messages at the foot of a phone screen used half its width; a message about one setup wizard step stayed up over the next; three settings with a value or code in their label broke into columns on a phone (image API, memory pooling, clean up tasks); Recent jobs in a node's details was cut off on a phone; hints too long for their box were cut without "…"; the Image and Video switch looked unlike the other switches; "Settings, logs and keys" had no color in the disk bar, which also still said Stash for Artifacts.

**Tests:** `chatthink.py` failed since writing speed is only shown from 8 tokens (the stub now counts thinking, as llama-server does); `addnode.py` asked Firefox for a permission it does not have; `mcpprogram.py` measured the inside of a closed fold.
