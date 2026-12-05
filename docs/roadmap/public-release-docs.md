---
title: Security page and README match the code before the public release
status: Built (this PR); docs only
size: S
release: 1.0
manual: Documentation only; the doc-drift test checks links and named files
---
(2026-12-05 release-readiness check) SECURITY.md said one admin and no roles, plain-text pooling, unsigned checksums and symlink gaps that were fixed; it now describes accounts, TLS pooling, signed checksums and node rollback, and adds a plain note that the code is AI-written with only the maintainers' own reviews. README platform status and download wording follow, and docs/BUILDING.md shows how to check the checksum signature by hand.
