---
title: Certificate swap without every node online, and an installer that does not follow links
status: Built (this PR); untested on the real cluster
size: M
manual: Unit tests cover both (controller_tls_handoff_test.go with real TLS connections, install_links_test.go). A real swap with a node switched off, and the installer on a real machine, need a hand test on the lab.
---
Two findings from the full code review (T1-16 and P2-18; OPEN-4 and OPEN-3 in the 2026-12-09 improvements list).

**Certificate swap.** A node used to save the new fingerprint up to 10 seconds before the controller served the new certificate, and a node that was offline had to be re-pinned by hand with `outpost repin`. Now the controller signs a handoff certificate with the old key that names the new fingerprint, saves it (`tls_handoff.pem`), switches, and only then tells connected nodes. The old certificate and the handoff are sent after the normal chain; `pinnedTLS` (`cmd/outpost/main.go`, `handoffLeadsTo`) accepts a certificate that its pin handed over to, up to 4 swaps back. A node that connects while on the waiting list is sent `node.repin` and leaves the list when it confirms (`cmd/outpost/controller_tls.go`, `clearRepin`, `repinReconnected`); when the list is empty the handoff is deleted and no longer sent. Nodes on a version without the handoff that were offline still need `outpost repin`. The Settings page still words the list as "run outpost repin on"; for nodes with this version that is no longer needed (page text not changed here).

**Installer.** `outpost install node` on Linux runs as root inside the account's home folder and the data folder that account owns. Creating the folders, writing `node.json`, handing the files to the account and writing the tray's autostart files and icon now go through `os.Root`, which refuses a link that leads out of the folder, and files are written to a new name and renamed so a link at the final name is replaced, not followed (`cmd/outpost/install.go`, `openNodeDir`, `writeRootFile`, `chownTree`). A default data folder that is a link out of the home folder stops the install with a hint to pass `--data`; a folder given with `--data` is used as given. The restore path is unchanged.

Untested: the real cluster, a real swap from a self-signed to a CA certificate in Firefox and Safari with the extra certificates in the chain, Windows and macOS nodes reconnecting through a handoff (same Go code, never run there).
