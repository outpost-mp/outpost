---
title: Only an admin publishes a task's build as a release
status: Built (this PR); unit tested
size: S
manual: A unit test calls the route as a plain user through the real router (TestPublishReleaseIsAdminOnly); there is no lab check or browser script for it.
---
Found by the December 2026 line-by-line review (API-1). **Publish release** on a task (`POST /api/tasks/{id}/publish`, `handlePublishArtifacts` in `cmd/outpost/controller_files.go`) stores the task's `outpost-<platform>` build outputs as the release that nodes and the controller update to and that new nodes install. The route sits under a task, so `scopeRule` treated it as the task owner's, and a plain account could store a binary of its own making as the cluster's release. It is now admin-only in `scopeRule` (`adminOwned` in `cmd/outpost/userdata.go`) and in the handler. The button is still drawn for a plain user on their own task and answers "only an admin can do this"; hiding it is left to the web UI work in progress.
