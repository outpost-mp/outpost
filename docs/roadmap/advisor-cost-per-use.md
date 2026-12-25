---
title: Rough cost of a second opinion in Settings
status: Built (this PR); untested with the real Claude API
size: S
release: 1.0
e2e: opinion.py
---
Settings → Models → Advisor showed Claude's price per million tokens, while the model picker of the message box showed a rough cost per use. Both now show the rough cost, worked out by the same function (`pickCost` in `web/planner.js`: about 8,000 tokens read and 1,000 written). The price per million tokens is in the line under the list. OpenRouter's model shows no cost in either place: its price is not in the settings.
