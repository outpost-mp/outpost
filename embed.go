// Package outpost holds the files that are compiled into the Outpost binary but live at
// the repository root (the web UI, the licence texts). go:embed cannot reach upward, so
// the main package in cmd/outpost reads them through this package.
package outpost

import "embed"

// WebFS is the web UI (web/index.html, web/app.js, ...), served by the controller.
//
//go:embed web
var WebFS embed.FS

// LicenseText is the AGPL-3.0 text (LICENSE), served at /licenses.
//
//go:embed LICENSE
var LicenseText string

// ThirdPartyNotices is THIRD_PARTY_NOTICES.txt, served at /licenses.
//
//go:embed THIRD_PARTY_NOTICES.txt
var ThirdPartyNotices string

// PreviewFS is the sandboxed live-preview frame (preview/frame.html, boot.js) and the
// bundled Mermaid library (preview/mermaid.min.js.gz, served gzip-encoded).
//
//go:embed preview
var PreviewFS embed.FS

// UserGuideFS is the user guide (docs/USER-GUIDE.md and its topic pages). Chats read the sections that match a
// question about Outpost itself (the about-outpost background skill), so answers come from the guide, not a guess.
//
//go:embed docs/USER-GUIDE.md docs/getting-started.md docs/troubleshooting.md docs/models.md docs/install.md docs/using-tasks.md docs/cluster.md docs/chat-and-api.md docs/operations.md docs/known-limits.md docs/users.md docs/security.md docs/integrations.md docs/images-generation.md docs/3d-models.md docs/remote-access.md docs/moving.md docs/own-repository.md
var UserGuideFS embed.FS
