---
title: A certificate other apps trust (the controller's own certificate authority)
status: Built (this PR); untested on the real cluster, with a real Home Assistant, and on real phones, Macs and Windows
size: M
e2e: trustcert.py
---
Apps such as Home Assistant refuse the certificate a controller makes for itself, and the guide had the user make a certificate authority by hand with OpenSSL. Now **Settings → Security and tokens → HTTPS certificate → Make a certificate other apps can trust** (also offered in the last setup step) has the controller make a small authority of its own (`ca.crt`, `ca.key` in its data folder, with second copies, in the backup), issue its HTTPS certificate from it for the names and addresses listed, and offer the authority's certificate as a download (`outpost-ca.crt`, any signed-in account) to add once to the other app, phone or browser. Opt-in: a controller where nobody presses the button is unchanged, and new installs keep the plain ten-year certificate (the owner's choices, 2026-12-27).

- **Nodes believe nothing new.** A node still pins one exact certificate. The issued certificate replaces the one in use through the same swap as a pasted one (`swapCertificateTurn` in `controller_tls.go`, the body of the old `handleSetTLS` unchanged), so connected nodes are told the new fingerprint and others get in through the handoff. It keeps the controller's key, so the public-key pin in a copied Add node command stays right.
- **Renewal.** 825 days, issued again by itself 60 days before the end from the same authority (`renewIssued`, hourly, at most one try a day, in `audit.log`). A pasted certificate is never renewed or replaced.
- **Limits.** The authority's certificate carries critical name constraints: private and loopback address ranges, `.local`, `.lan`, `.home.arpa`, `.internal`, `localhost`, the machine's name, and what was listed when it was made; it cannot make further authorities and is for server certificates only. A name outside them is refused with what to do (a new authority). Tests check Go and OpenSSL refuse a certificate outside the limits.
- **Damage.** The authority is read only when asked for, never at start: with its files damaged beyond their second copies the controller serves as before and Settings asks for a new authority.
- **`outpost launch`** handed a tool the served certificate as its only root. Tools built on Node refuse that when the certificate was issued by an authority (also one the user made by hand, as the Home Assistant guide had it). It now hands over the root the controller sent along, found by signature from the pinned certificate, and says so when the controller sent none (`launchRoots` in `cli_launch.go`).

Code: `cmd/outpost/controller_ca.go`, `controller_tls.go`, `cli_launch.go`, `web/settings.js`, `web/wizard.js`. Tests: `controller_ca_test.go`, `testing/e2e/trustcert.py`. Docs: `docs/operations.md` (A certificate other apps trust), `docs/integrations.md`.

Left out on purpose: nodes trusting the authority instead of the exact certificate; certificates for other machines; Let's Encrypt built in.

Untested: the real cluster; adding `outpost-ca.crt` on real iPhones, Macs, Android phones and Windows, and whether each enforces the limits; Safari on a real device; Firefox and WebKit; a renewal after two real years (the tests move the clock).
