---
title: Phone web UI check (December 2026)
status: Built (this PR); untested on a real phone
size: S
e2e: phonesweep.py
---
A pass over the web UI at phone widths (390 and 430 px, light and dark) in Chromium and WebKit after the premium-feel merge. Fixed: Esc now closes the phone drawer (a menu or dialog on top of it closes first); in a narrow chat box the model box and Send always share the second line, so a phone without the Dictate button no longer fits the model box on the first line and leaves Send alone below it (WebKit also let the page scroll sideways there); an answer's action buttons fit one line at 390 px instead of leaving "Branch" alone; the New project dialog's "Start from a git repository" link wraps instead of running past the dialog. `testing/e2e/phonesweep.py` repeats the whole sweep. Untested on real iPhones and Android phones: the on-screen keyboard, long-press menus on answers (iOS may show its own text selection as well), and the Back button or swipe with the drawer open (Back still leaves the page rather than closing the drawer).
