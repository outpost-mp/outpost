---
title: Planner picker and Second opinion walked in three browsers
status: Built (this PR); untested in real Safari, on a real phone and with the real Claude and OpenRouter APIs
size: S
release: 1.0
e2e: plannerpick.py, opinion.py
---
The model picker, project chat answers and Second opinion used by hand in Chromium, Firefox and WebKit, desktop and phone width, light and dark. Fixed:

- The picker's search box lost the focus after each letter, so only one letter could be typed. It keeps the focus and the caret now.
- Esc did not close the picker when it was opened with the mouse in Safari, or after a click inside it.
- A paid model picked for a task stayed picked in other projects and new chats. It is forgotten when you leave the place where you picked it.
- Task mode of a new chat still showed the **Answer with** cards, which are about Ask. It shows the examples only.
- **Second opinion** was offered under lines Outpost writes itself ("Started a thread for this:") and, with a paid advisor, in Local-only mode, where it can only fail.
