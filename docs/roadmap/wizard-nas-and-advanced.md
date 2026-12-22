---
title: Network share and advanced setup in the wizard
status: Built (this PR); untested with a real NFS or SMB server from the wizard
size: M
e2e: wizard.py
---
Asked by the owner 2026-12-22 (the wizard only said a NAS could be set up later). The Models step's third choice, **On a NAS or file server**, takes an NFS or SMB share (server, folder, user) or a folder that is already mounted, adds the network model folder (`/api/model-shares`) and shows the `sudo outpost share mount ...` command. It stays a pasted command because the confined service may not mount. The step follows the folder until it connects; **Test connection** (`POST /api/model-shares/{id}/test`, admins only; asked by the owner the same day) reads it, then writes, reads back and removes a 1 MB file; **Next** saves *Download here* and *Add new models*, or waits with downloads until the folder answers. A share that never connected is taken off the list by Skip, Change or another choice. With downloads going there, the starter model step stores the model in the folder first and then loads it.

**Advanced setup** (`web/wizardadv.js`) is an optional second wizard in the same frame, from the summary or Settings → Storage and backup: power and memory, tasks (Allow commands per node, sandbox), cloud and web, alerts, nightly backup. No new settings.

Fixed with it: a new controller said "0 B free" because its models folder did not exist yet (now made at start), and a mount point whose share is not mounted counted as reachable for a moment (`shareAwaitsMount`), which would have offered the controller's own disk as the share. A nightly backup to such a folder now fails with that reason (`backupDirAwaitsMount`). Settings also still called pooling traffic unencrypted, which stopped being true in 1.0.
