---
title: Guide to reaching the cluster away from home
status: Built (this PR); docs only; the real Tailscale service, phones and a real router are untried
size: S
manual: A docs page about outside VPN tools; the lab has no network outside the home one
---
[docs/remote-access.md](../remote-access.md) gives Tailscale (with `tailscale serve`) and WireGuard recipes that keep the
controller off the internet, what to set in Outpost (trusted proxy `127.0.0.1`, address used in links) and what was
tried. Gap 5 in [competitive-landscape.md](../competitive-landscape.md). No product code changed.
