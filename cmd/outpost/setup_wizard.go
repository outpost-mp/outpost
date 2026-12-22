package main

import "log"

// The setup wizard (web/wizard.js) is shown once, to an admin, after the first password is chosen on a fresh
// controller. It has no settings of its own: every step writes a setting that already exists. The only state
// is whether it is still due, kept in Settings.SetupWizard so a restart in the middle keeps it due.
const (
	wizardDue  = "due"
	wizardDone = "done"
)

// decideSetupWizard runs once at startup, after the admin accounts are loaded. A controller that has never
// decided gets "due" only if it has no password yet (a fresh install); an install from before the wizard
// existed already has a password and goes straight to "done", so upgrading never shows it.
func (c *Controller) decideSetupWizard() {
	fresh := c.needsSetup()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings.SetupWizard != "" {
		return
	}
	c.settings.SetupWizard = wizardDone
	if fresh {
		c.settings.SetupWizard = wizardDue
	}
	if err := c.saveSettingsLocked(); err != nil {
		log.Printf("settings: %v", explainErr(err))
	}
}
