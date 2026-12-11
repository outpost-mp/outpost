---
title: Skills (Claude-style instruction folders) in chat
status: Built (this PR); untested with real local models and on the real cluster
size: L
e2e: skills.py
manual: Whether real local models pick the right skill and write good ones needs a real node model; the Go tests script the model.
---
Mark asked (2026-12-11) for skills "similar to how Claude does it", with `3d-modeling` and `image-generation` as the first two built-in skills, user skills, and a chat that can make and save a skill when asked. A skill is a folder with `SKILL.md` (front matter `name`, `description`, optional `allowed-tools`) plus text files. Built-ins are embedded (`cmd/outpost/skills_builtin/`); people's skills are stored per owner with the last 10 versions (`skills.go`, `<data>/skills/`). Routes in `skills_http.go` (list, new, upload zip or SKILL.md, get a version, download zip, save version, rename, restore, share, turn off, duplicate, delete); owners only, admins included, with admin-only sharing. Chat (`skills_chat.go`, on the cluster tools): `use_skill`, `read_skill_file`, `save_skill` (a card with no Always allow), and `make_image` / `make_3d_model`, offered only after a skill that allows them is loaded and asking before they run. ＋ > Skills and `/name` pick a skill for one message, for any model. Skills page `web/skills.js`; switch under Settings (`chat_skills`). Plugins with hooks stay dropped; this is the skills part only. Untested: real local models choosing and writing skills, real image and OpenSCAD runs from a skill, zips from other apps, Firefox, Safari, phones.
