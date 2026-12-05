---
title: Signed release checksums
status: Built (this PR); the first signed release is checked by hand; untested against a real GitHub release
size: S
release: 1.0
manual: Covered by Go tests (release_sign_test.go, with a signature made by the workflow script); the first signed release is checked by hand
---
(2026-12-05 full code review, T2-6, owner's go-ahead): the build workflow signs `SHA256SUMS` with an Ed25519 key kept as a repository secret and publishes `SHA256SUMS.sig` (`.github/sign-sums.sh`); a controller following the default repository refuses a release whose signature is missing or wrong once the public key is built in (`release_sign.go`, `releaseSigningKey`, set to the owner's public key on 2026-12-05); not checked for a repository the owner chose or for branch builds; does not cover someone who can push to `main`; binaries stay without code signing
