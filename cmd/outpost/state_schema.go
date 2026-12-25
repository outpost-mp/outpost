package main

// A schema marker for the controller's state files (docs/operations.md, "Before each controller update").
//
// state-schema.json in the data folder says which shape the files in it have. Outpost refuses to start on a
// folder written with a higher schema than it understands, so a rollback never reads newer data and then writes
// it back in the older shape. One marker covers every file (settings, accounts, chats, tasks...) with no change
// to any load path; users.json is a bare list, so a number inside each file is not possible everywhere.
//
// Rule: stateSchema goes up only when an older Outpost would misread or drop what a newer one wrote (a field
// that changes meaning, a file split in two, a folder reshaped). A new optional field never bumps it. A bump
// that reshapes a folder (chats, tasks...) must also make saveStateBeforeUpdate copy that folder, because the
// copy is what the refusal message points the owner to.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const stateSchema = 1

const stateSchemaFile = "state-schema.json"

type stateMark struct {
	Schema    int       `json:"schema"`
	WrittenBy string    `json:"written_by"`
	At        time.Time `json:"at"`
}

// readStateMark returns the marker in dir; ok is false when there is none or it cannot be read (data from
// before the marker existed, or a damaged file, which is simply rewritten).
func readStateMark(dir string) (m stateMark, ok bool) {
	b, err := os.ReadFile(filepath.Join(dir, stateSchemaFile))
	if err != nil || json.Unmarshal(b, &m) != nil || m.Schema < 1 {
		return stateMark{}, false
	}
	return m, true
}

// checkStateSchema refuses a data folder written with a newer schema than this program reads. agentDir is where
// the state-before-<version> copies live.
func checkStateSchema(dataDir, agentDir string) error {
	m, ok := readStateMark(dataDir)
	if !ok {
		return nil
	}
	if m.Schema > stateSchema {
		return fmt.Errorf("the data in %s was written by Outpost %s (state format %d) and this is Outpost %s, which reads up to format %d. "+
			"Starting would rewrite it in the older shape and lose data. %s",
			dataDir, orUnknown(m.WrittenBy), m.Schema, Version, stateSchema, restoreAdvice(agentDir, m.WrittenBy))
	}
	if m.WrittenBy != "" && compareVersions(m.WrittenBy, Version) > 0 {
		log.Printf("state: the data was last written by Outpost %s, newer than this %s; its format (%d) is the same, carrying on", m.WrittenBy, Version, m.Schema)
	}
	return nil
}

func orUnknown(v string) string {
	if v == "" {
		return "a newer version"
	}
	return v
}

// restoreAdvice names the copy the owner can put back: the lowest state-before-<version> newer than this
// program, which is the one taken just before the first move up from here.
func restoreAdvice(agentDir, writtenBy string) string {
	ents, _ := os.ReadDir(agentDir)
	var cands []string
	for _, e := range ents {
		v := strings.TrimPrefix(e.Name(), "state-before-")
		if e.IsDir() && v != e.Name() && compareVersions(v, Version) > 0 {
			cands = append(cands, v)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return compareVersions(cands[i], cands[j]) < 0 })
	again := fmt.Sprintf("install Outpost %s or newer again", orUnknown(writtenBy))
	if inContainer() {
		again = fmt.Sprintf("run the image of Outpost %s or newer again", orUnknown(writtenBy))
	}
	if len(cands) > 0 {
		return fmt.Sprintf("To go back to this version's data: stop the controller, copy the files in %s over the data folder (this loses what was changed since), then start it. Or %s and nothing is lost.",
			filepath.Join(agentDir, "state-before-"+cands[0]), again)
	}
	return fmt.Sprintf("No state-before copy is kept for this. To go on, %s, or restore a backup made by this version.", again)
}

// writeStateMark records the schema and version of the program that is about to write state, when they differ.
func writeStateMark(dataDir string) {
	if m, ok := readStateMark(dataDir); ok && m.Schema == stateSchema && m.WrittenBy == Version {
		return
	}
	b, _ := json.MarshalIndent(stateMark{Schema: stateSchema, WrittenBy: Version, At: time.Now().UTC()}, "", "  ")
	if err := writeFileAtomic(filepath.Join(dataDir, stateSchemaFile), b, 0o600); err != nil {
		log.Printf("state: could not write %s: %v", stateSchemaFile, explainErr(err))
	}
}

// checkBackupSchema runs on an unpacked backup before a restore touches anything: a backup made by a newer
// Outpost than this one reads would be loaded in the wrong shape.
func checkBackupSchema(stage string) error {
	m, ok := readStateMark(stage)
	if ok && m.Schema > stateSchema {
		return fmt.Errorf("this backup was made by Outpost %s (state format %d); this is Outpost %s, which reads up to format %d. Restore it with Outpost %s or newer",
			orUnknown(m.WrittenBy), m.Schema, Version, stateSchema, orUnknown(m.WrittenBy))
	}
	return nil
}
