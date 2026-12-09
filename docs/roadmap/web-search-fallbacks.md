---
title: Reliable chat web search without a key (Mojeek, SearXNG, a useful failure note)
status: Built (this PR); untested against the live engines
size: S
manual: Live DuckDuckGo, Mojeek and SearXNG cannot be reached from the build box; the Go tests use stubs for every engine
---
Chat web search failed with "DuckDuckGo blocked or rate limited" and no key. DuckDuckGo's HTML page often refuses server and VPN addresses, which Outpost cannot change, so `webSearch` (`websearch.go`) now tries a saved SearXNG server first (`SearxngURL` setting, JSON format, private addresses allowed), then DuckDuckGo (extra browser-like headers, skipped for 10 minutes after a block), then Mojeek's results page (no key), then Brave when a key is saved. When all fail, the error lists each engine's failure and points to Settings, Web search (`#/settings`), which now has a SearXNG address field beside the Brave key; the note shown in chat keeps up to 600 characters of it. The address is checked on save and on config import (`normSearxngURL`). Untested: the live Mojeek page layout (the parser matches `a.title` and `p.s` and may need adjusting), live DuckDuckGo, and a real SearXNG server.
