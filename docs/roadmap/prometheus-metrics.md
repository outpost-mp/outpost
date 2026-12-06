---
title: Prometheus /metrics and Grafana dashboard
status: Built (this PR); untested against a real Prometheus and Grafana
size: S
manual: Read-only text endpoint; unit-tested for content and escaping. Needs a real Prometheus and Grafana to check scraping and the dashboard import.
---
Survey rank 2. `GET /healthz` already existed (public, counts only), so this adds `GET /metrics` (`cmd/outpost/metrics.go`) in the Prometheus text format: nodes known and online, tasks by status, per node up, CPU, RAM, GPU use, GPU memory, GPU temperature, running jobs, requests in flight, paused, loaded model. It needs an admin session or a full-access API token (node and model names are in it); a chat, images, MCP or run-scoped token is refused, and so is a plain user. No chats, tasks, prompts or per-person data. `docs/grafana/outpost-dashboard.json` is an importable dashboard. Documented in `docs/operations.md`.
