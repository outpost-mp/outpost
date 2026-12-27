---
title: The nightly browser tests also run in Safari's engine
status: Built (this PR); both halves tried on GitHub from a branch
size: S
e2e: manytabs.py, speech.py
---
The nightly E2E workflow runs every browser script in Playwright's WebKit on `dev`, shared by two machines, next to
Chromium and Firefox. Until now WebKit only ran by hand.

Two scripts needed a change. `speech.py` leaves out the recording in WebKit, which has no fake microphone; the audio file
part still runs. `manytabs.py` hung there: Playwright's WebKit on Linux used a new connection for each request (HTTP/1.1),
and most likely ran out of them with eight live streams open; each of its two lanes now has a browser of its own. A tab
that stops answering now fails one check there instead of holding the run for 45 minutes.

Not covered: a real Safari, on a Mac or an iPhone, and dictation in Safari.
