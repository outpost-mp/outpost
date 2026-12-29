---
title: Typed messages and plans are formatted
status: Built (this PR); not tried in real Safari or on a real phone
size: S
e2e: typedtext.py
---
A sent message (chats, project chats, tasks) and a plan's description and subtask instructions show `code`, **bold**, "- " and numbered lists and fenced code blocks. Everything else stays as typed: headings, underscores, single asterisks, HTML, line breaks, diffs, an unclosed fence, numbers out of order. Copy, Edit, the plan editor and what the models receive use the original text. Code: `mdTyped` in `web/markdown.js`.
