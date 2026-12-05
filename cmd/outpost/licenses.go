package main

import (
	"fmt"
	"net/http"
	"os"

	"outpost"
)

// Outpost is AGPL-3.0 (LICENSE). Section 13 asks that users of the web UI can get the source,
// so the licence texts ship inside the binary and are served at /licenses.
var licenseText = outpost.LicenseText

var thirdPartyNotices = outpost.ThirdPartyNotices

const sourceURL = "https://github.com/outpost-mp/outpost"

func licensesText() string {
	return fmt.Sprintf("Outpost %s\nCopyright (C) 2026 Mark (markpruden)\nLicensed under the GNU Affero General Public License v3.0 (SPDX: AGPL-3.0-only).\nSource code: %s/tree/v%s\n\n%s\n\n%s",
		Version, sourceURL, Version, licenseText, thirdPartyNotices)
}

// handleLicenses is public on purpose: the login page links to it.
func handleLicenses(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, licensesText())
}

func runLicenses() {
	fmt.Fprint(os.Stdout, licensesText())
}
