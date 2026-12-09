---
title: Restore with --no-service starts the controller again
status: Built (this PR); untested on the real cluster
size: S
manual: Needs systemd on a machine with a running controller service; unit tests do not start services
---
`install controller --restore FILE --force --no-service` stopped the service and never said to start it. Now `stopControllerService` stops it only if it is running and reports that, and after a restore (or one refused before anything moved) the service is started again; after one that stopped partway it prints the exact `systemctl start` command instead. Code: `cmd/outpost/backup.go`, `install.go`.
