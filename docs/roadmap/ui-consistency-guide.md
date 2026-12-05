---
title: UI consistency pass and design guide
status: Built (this PR); real phones, Safari and Firefox untested
size: S
release: 1.0
manual: Covered by cmd/outpost/web_terms_test.go (banned words, color fallbacks, no color emoji, theme contrast); the wording itself is a read-through
---
Owner asked 2026-12-05 for a whole-UI check. One name per thing (Allow commands, saved task, Images, cap, project chat), stale screen names fixed, US spelling, status words in sentence case, a dark-theme warning color that passes contrast, one primary-button style, four undefined CSS tokens replaced, and color emoji replaced by monochrome SVG symbols (the reaction picker keeps its emoji). Discover models shows a blue button only on the row that is Recommended. `docs/DESIGN.md` records the rules and `cmd/outpost/web_terms_test.go` checks them in CI. Findings: `reviews/ui-consistency-review.md` in the project files. Still open: Go-side messages still say "exec node" and "licence".
