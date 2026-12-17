---
title: Premium feel review: layout changes (task pane, sidebar, new chat, Settings)
status: In progress on the premium-feel branch; not merged; untested on the real cluster, Firefox, Safari and real phones
size: L
e2e: projpane.py, panelresize.py, chattask.py, chatsidebar.py, groups.py, settingssearch.py, connectors.py, sshservers.py, httpapis.py, bgskills.py, updinterval.py, wizard.py, nodesscale.py, research.py, researchpane.py, chatpicker.py, energy.py
---
The layout proposals from the 2026-12-17 review (review page: build-shots/premium-feel-review/index.html in the project files), built on one branch so the owner can try them on the cluster before anything reaches dev. Follows [premium-feel-review](premium-feel-review.md).

Built so far:

- Item 3, task and thread pane: a task or thread beside a chat or project chat takes 60% of the page until the person drags the divider (`frac` in `sideResizer`, app.js; `PJ_W_TASK` in project.js). A dragged width is still remembered; double-click returns to 60%.
- Item 3, sidebar: a plain chat that holds nothing but the task it started is listed once, as the task (`soloTaskChat`, groups.js). A search or filter lists the chat again.
- Item 4, first step: a new plain chat is one block mid-page: the quiet line, the model choice, then the message box (`.chat-fresh`, set in `chatPickRender`, chat.js). The box's own model list is hidden until the chat has a message, so the choice is shown once. Phones keep the box at the bottom. The cards stay (23 browser scripts use them); replacing them with one custom menu is still open.
- Settings audit (item 6): a **Chat** section holds what chats may use (cluster tools, skills, web search, "Search with", internal links) and the background skills; it saves as you change it, through the same request as the planner defaults (`set-chat-save` in settings.js). A **Connections** section holds connectors, SSH servers and HTTP APIs; each add form is folded under its list. Prices and limits moved from the switch labels to the help line under them. The command sandbox moved to Security, and Run setup again to Storage and backup.
- Settings, Advanced folds (`details.set-adv`, looked through by the Settings search, which opens a fold that holds a match): HTTPS certificate, reverse proxies and browser origins (CORS) under Security; node health colors under Nodes; llama.cpp builds under Updates. The update server type and "Keep the controller's copy" sit in a fold inside their cards.
- Settings removed: the update check interval box (the 6-hour default stays; the API and config file still take `github_check_hours`, and saving the Updates card no longer sends it) and the "Detailed list" switch.
- The controller's copy of a model is now always kept while Local-only mode is on (`freeControllerCopy`), because a freed copy could not be downloaded again. The review proposed removing the switch; it was kept, under Advanced, because turning it off silently would delete copies on clusters that chose to keep them.
- Keep, merge or drop: the Nodes page's Detailed list view is removed (`nodeDetailView`, its styles and switch); clicking a row in the List already opens the same card.
- Keep, merge or drop: **Spending is now Usage** (same route, `#/spending`): local tokens, local answers and the electricity estimate lead; the cloud tiles, chart, task table and monthly cap show only when a cloud key is saved, a cap is set or the month has cloud calls (spending.js).
- Keep, merge or drop: the **New** menu holds New chat and New project only; images and 3D models start from the chat's ＋ menu or Ctrl+K (their pages stay).
- Keep, merge or drop: **Research is a mode** of the message box in a plain chat too (Ask | Task | Research, as in a project), not a card or a model-list entry.
- Item 9, sidebar: the filter is an icon inside the search box (its count shows how many are set; Esc or a click elsewhere closes the lists) and New group is the ＋ beside it, so the sidebar loses one row.
- Not built from the keep, merge or drop table: merging Compare, "Try on…" and "Try a model on my chats" (the review marked it "merge later").
- Item 5, project header: in a project the chat's own top row (title, Instructions, New thread) sits in the project's bar (`chatChrome` moves `.chat-top`), so the page has one header row on a desktop and two on a phone (was two and three). The 360 px chat rail was not built: the thread pane already takes 60%.
- Item 8, Nodes: the "Everything runs vX" bar is a quiet line without a frame, so only notices that need a click are boxed.
- Item 10, wording: `countOf` in about 20 more messages ("2 files put back", "1 job still running"), the same in the Pause and Restart questions, American spelling in the starters and built-in skills. Left: "exec enabled" versus "exec on", page subtitles, empty states, the 21 type sizes.
