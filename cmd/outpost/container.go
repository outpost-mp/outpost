package main

// Outpost in a container (docs/containers.md). The image sets OUTPOST_CONTAINER=1, and then the image alone decides
// the version: the program never switches to a copy in the data folder, keeps none there, and offers no update and no
// rollback of itself. A volume outlives the container, so without this a newer copy left in it would be started
// whatever image is run, and going back to an older image would do nothing.

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// containerHost stands for the host name in where.json: each new container has another name, and is not another machine.
const containerHost = "a container"

const msgImageDecides = "runs in a container, where the image decides the version: pull another image and start the container again from it"

// inContainer reports whether this program is the one in Outpost's container image.
func inContainer() bool { return os.Getenv("OUTPOST_CONTAINER") == "1" }

// needAdvertise refuses a controller in a container that was not told its address. The one it could work out is the
// container's own, which other machines cannot reach, and every join code would carry it.
func needAdvertise(advertise string) error {
	if inContainer() && advertise == "" {
		return errors.New("in a container the controller cannot tell which address your other machines reach it at. Add --advertise https://ADDRESS:8443 after \"controller\", with the address or name of the machine that runs the container")
	}
	return nil
}

// noteNewImage keeps a copy of the small state files when a newer image starts on data an older version wrote, as
// installing an update does before it switches. A copy that fails is only logged: the old version is gone already, and
// refusing to start would not bring it back.
func (c *Controller) noteNewImage() {
	m, ok := readStateMark(c.dataDir)
	if !inContainer() || !ok || m.WrittenBy == "" || compareVersions(m.WrittenBy, Version) >= 0 {
		return
	}
	if err := os.MkdirAll(c.agentDir(), 0o755); err != nil {
		log.Printf("no copy of the data from before %s was kept: %v", Version, explainErr(err))
		return
	}
	if err := c.copyStateFiles(Version); err != nil {
		log.Printf("no copy of the data from before %s was kept: %v", Version, explainErr(err))
		return
	}
	log.Printf("this image runs %s and the last one ran %s; a copy of the settings, accounts and node list is in %s", Version, m.WrittenBy, filepath.Join(c.agentDir(), "state-before-"+Version))
}

// imageVersion is the version of rel when there is an image of it: only stable releases have one, branch builds do not.
func imageVersion(rel *Release) string {
	if strings.Contains(rel.Version, "-") {
		return ""
	}
	return rel.Version
}
