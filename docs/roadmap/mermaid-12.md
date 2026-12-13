---
title: Mermaid 12 for diagram previews
status: Built (this PR); untested on Safari and real phones
size: S
e2e: preview.py
---
The live preview's bundled Mermaid moves from 11.17.2 to 12.4.1 (`preview/mermaid.min.js.gz`, served by `cmd/outpost/preview.go`, drawn by `preview/boot.js`). Mermaid 12 bundles the ELK layout and uses it by default for flowcharts, class, state, ER and requirement diagrams; a diagram can ask for the old layout with `layout: dagre` in its front matter. Outpost keeps passing `theme: default` or `theme: dark` to match the page, so colours stay as before while shapes get Mermaid 12's `neo` look. The compressed file grows from about 0.98 MB to 1.66 MB in every binary. Mermaid 12 needs an ES2024 browser (Safari 17.4 or newer). elkjs is EPL-2.0 OR GPL-3.0-or-later and is used under GPL-3.0-or-later; `THIRD_PARTY_NOTICES.txt` lists it and Mermaid's own notice. Checked on the e2e rig in Chromium: flowchart, sequence, mindmap, class, ER, state, KaTeX maths, architecture and a dagre front-matter diagram, light and dark, inside the preview frame's CSP, plus the parse-error message.
