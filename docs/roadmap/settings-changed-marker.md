---
title: Mark settings changed from their default
status: Built (this PR); untested on the real cluster and in Firefox
size: S
release: 1.0
e2e: setdefaults.py
---
Survey 2026-12b idea 8, narrowed by Mark on 2026-12-21 ("maybe just a way to tell something isn't the default option"): no change history, only a marker. Each cluster setting on the Settings page that differs from a fresh install shows a dot and **Changed** beside its label (the default in its tooltip) with a **Reset** button, and the section's link in the Settings list gets a dot. Defaults come from the controller (`settingsDefaults` in `controller_settings.go`, sent as `defaults` with `GET /api/settings`); `TestSettingsDefaultsMatchAFreshView` keeps them equal to what a fresh controller shows. The field list is `SET_DEFAULT_FIELDS` in `web/settings.js`. Reset puts the default into the field and lets it save its usual way (a self-saving switch at once, a Save-button card through the save bar). Keys, addresses and notification targets are not marked.
