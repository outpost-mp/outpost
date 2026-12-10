---
title: Instance name and accent color
status: Built (this PR); checked on the e2e rig in Chromium, not on Firefox, Safari or real phones
size: S
manual: Look at one real controller in Firefox with a name and each accent in light and dark.
---
An admin can name this controller and pick one of five accent presets (teal, green, purple, orange, rose; blue is the default) under Settings → Display and alerts → Name and color. The name replaces "Outpost" in the sidebar and phone top bar and gives tab titles like "Chat · Home lab"; the accent recolors buttons, links and highlights, and the logo mark follows it. Both are blank by default and the page is unchanged. The favicon stays. Stored as `instance_name` and `instance_accent` in the settings, handed to every signed-in page in `/api/me` (`brand`), included in config export and import (`config_export.go`). Presets only, with light and dark values in `web/style.css` (`:root[data-accent=...]`). From survey 2 idea 10; mockup in `design/instance-name/`.
