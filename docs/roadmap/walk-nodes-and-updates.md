---
title: Node pauses and the update table walked in three browsers
status: Built (this PR); untested on a real laptop, a real phone and a real cluster update
size: S
release: 1.0
e2e: laptop.py
---
The Nodes page with laptops on battery, too hot and with a game running, and the update bar in each state of an update in waves, used by hand in Chromium, Firefox and WebKit, desktop and phone width, light and dark. Fixed:

- A laptop resting on battery or heat had the green dot of a working node and a warning color in its details. Resting is normal, so both are neutral now.
- On a phone the node's name was squeezed by a long model name, and in the update table the **Progress** column was off the screen: while machines install, it takes the place of **Available** (the bar above names the version).
- "1 setting match" in a node's settings search.
