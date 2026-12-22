package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSetupWizardDueOnlyOnFreshInstall(t *testing.T) {
	// A fresh controller (no password yet) shows the wizard once the password is chosen.
	c := chatController(t)
	c.decideSetupWizard()
	if c.settings.SetupWizard != wizardDue {
		t.Fatalf("fresh install: %q", c.settings.SetupWizard)
	}
	// Choosing the password, or a restart in the middle, keeps it due.
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin, Pw: adminRecord{Hash: "x"}}}
	c.decideSetupWizard()
	if c.settings.SetupWizard != wizardDue {
		t.Fatalf("restart mid-wizard: %q", c.settings.SetupWizard)
	}
	view := func() bool {
		rec := httptest.NewRecorder()
		c.handleGetSettings(rec, httptest.NewRequest("GET", "/api/settings", nil))
		var v map[string]any
		json.Unmarshal(rec.Body.Bytes(), &v)
		return v["setup_wizard_due"] == true
	}
	if !view() {
		t.Fatal("settings must say the wizard is due")
	}
	// Finishing (or Finish later) ends it, and false never brings it back.
	for _, body := range []string{`{"setup_wizard_done":true}`, `{"setup_wizard_done":false}`} {
		rec := httptest.NewRecorder()
		c.handleSaveSettings(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if c.settings.SetupWizard != wizardDone || view() {
		t.Fatalf("after finishing: %q", c.settings.SetupWizard)
	}

	// An install from before the wizard already has a password: upgrading never shows it.
	d := chatController(t)
	d.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin, Pw: adminRecord{Hash: "x"}}}
	d.decideSetupWizard()
	if d.settings.SetupWizard != wizardDone {
		t.Fatalf("upgrade: %q", d.settings.SetupWizard)
	}
}

// The wizard's Models step shows the controller's free space. On a new controller the models folder did not exist
// yet, and measuring a missing folder gave "0 B free".
func TestFreshControllerHasFreeSpace(t *testing.T) {
	c := chatController(t)
	if err := os.RemoveAll(c.modelsStoreDir()); err != nil {
		t.Fatal(err)
	}
	c.loadModels()
	if diskFree(c.modelsStoreDir()) == 0 {
		t.Fatal("no free space reported for a new models folder")
	}
}
