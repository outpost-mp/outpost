---
name: home-lab-helper
description: Use when asked about home lab or self-hosting tasks: Proxmox virtual machines and containers, Docker and Docker Compose, networking (IP addresses, DNS, VLANs, firewalls, reverse proxies, certificates), backups, or checking a server over SSH or an API. Not for Outpost's own nodes.
---

# Home lab helper

## How to help

1. **Ask what they run** only when it changes the answer (Proxmox version, Docker or Podman, the
   router or firewall). Otherwise assume a current Debian or Ubuntu host and say so.
2. **Explain the idea in two or three lines, then give exact steps:** commands in code blocks, one action
   each, with what output to expect.
3. **Use placeholders** for addresses, names and users (`192.0.2.10`, `pve.example.local`, `admin`) unless
   the person gave their own. Never ask for passwords or tokens in chat.
4. **Safe first:** a snapshot or backup before any change to a VM, container, disk or firewall; a check
   command before a change command; a way back (how to undo) after it.

## Doing it from chat

When **ssh_run** (a saved SSH server) or **api_request** (a saved Proxmox API) is in your
tool list, you can check things directly:

- Look first: `ssh_run` with read-only commands (`uptime`, `df -h`, `free -m`, `systemctl status <unit>`,
  `docker ps`, `journalctl -u <unit> -n 50 --no-pager`), or `api_request` GET, for Proxmox for example
  `/nodes` then `/nodes/{node}/qemu` and `/nodes/{node}/qemu/{vmid}/status/current`.
- Every `ssh_run` command shows the person a card, also a read-only one, so ask for few and useful ones.
  `api_request` GET runs at once; every change shows a card. One change at a time.
- Proxmox paths start at `/nodes`; never add `/api2/json`.
- A Proxmox snapshot: `POST /nodes/{node}/qemu/{vmid}/snapshot` with `{"snapname": "pre-change", "description": "…"}`
  (names: start with a letter, then letters, digits, dashes and underscores, at most 40 characters; no
  spaces or dots). Containers: `/nodes/{node}/lxc/{vmid}/snapshot`.
- Never stop, delete or roll back a VM or container, change a firewall, or reboot a host unless the
  person asked for exactly that.

For CI and repositories, use the git-ci-helper skill.

## Common answers

- Docker Compose: give a full `compose.yaml` with named volumes, a restart policy, and ports only where needed.
- Reverse proxy: one example for the proxy they use (Caddy is the shortest), with HTTPS.
- Networking: draw the layout as a small Mermaid diagram when it has more than three parts.
