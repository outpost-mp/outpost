---
title: Writes from another origin are refused
status: Built (this PR); checked in Chromium and Firefox on the e2e rig; untested behind a reverse proxy and in Safari
size: S
release: 1.5
manual: A browser check: the unit test covers the rule, the e2e scripts cover that Outpost's own pages still work; a second web program on the same host needs a real setup.
---
From the 2026-12-12 run-through. The sign-in cookie is `SameSite=Strict`, which keeps other sites out, but a browser's "site" is wider than an origin: another web program on the same host name or address (a different port), or on a sibling name of the same domain, is the same site, and requests from its pages carried the cookie. Every request that changes something (not GET, HEAD or OPTIONS) and is marked by the browser as not coming from an Outpost page (`Sec-Fetch-Site` other than `same-origin` or `none`) is now answered 403 before any handler runs when it carries the cookie or goes to `/api/`, which also covers signing in, first-run setup and invite links, where there is no cookie yet (`crossSiteSessionWrite` in `cmd/outpost/security_headers.go`). The model APIs called with a token from a page of an allowed origin, the command line client and other programs that are not browsers are untouched, and so are browsers too old to send the header. Test: `TestCrossSiteSessionWriteRefused`. `docs/security.md` item 7.
