---
title: Certificate name test runs with the openssl of macOS
status: Built (this PR); untested on a real Mac until the lab's macOS run
size: S
manual: A Go test; the lab's macOS run is what checks it on a Mac
---
`TestOneWordNameCoversOnlyItself` passed `-verify_hostname` to `openssl verify`, which LibreSSL (macOS) does not have. The
option is gone, and a refusal now counts only when openssl names the name limits as the reason (issue 1184).
