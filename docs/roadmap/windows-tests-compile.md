---
title: Tests compile for Windows again
status: Built (this PR); `GOOS=windows go vet ./...` passes on Linux; the tests themselves were never run on Windows
size: S
release: 1.5
manual: Windows only: `go test ./...` on a real Windows machine has not been tried.
---
From the 2026-12-12 run-through (RT-13). Three test files asked "is this process still running" with a Unix-only call, so the test package could not be compiled for Windows and `go vet` could not check the Windows-only code together with its tests. The question now goes through a small helper with one version per system (`pidalive_unix_test.go`, `pidalive_windows_test.go`), and `sh testing/run_all.sh fast` vets for Windows too, so this stays true. No product code changes.
