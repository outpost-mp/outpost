package main

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A chat that changes a skill sends the new text only. The skill's other files and the tools it may use were gone from the
// new version, without a word.
func TestSkillChangedInAChatKeepsItsFiles(t *testing.T) {
	c, a, _ := clusterFixture(t)
	c.settings.ChatSkillsOff = false
	md := buildSkillMD("notes", "Use when asked.", "Old text.", []string{toolMakeImage})
	if _, _, err := c.saveSkillVersion(adminID, "", map[string]string{skillMDName: md, "ref/one.md": "one", "ref/two.md": "two"}, "uploaded", true); err != nil {
		t.Fatal(err)
	}
	ct := c.newClusterTools(a.ID, true, "")
	st := c.newSkillTools(adminID, "")
	card := answerCard(t, c, a, "yes")
	st.run(context.Background(), ct, toolSaveSkill, map[string]any{"name": "notes", "description": "Use when asked.", "instructions": "New text.", "files": map[string]any{"ref/two.md": "2"}})
	<-card
	x := c.ownSkillByName(adminID, "notes")
	files, v, err := c.skillFiles(adminID, x.ID, 0)
	if err != nil || v.N != 2 || !strings.Contains(files[skillMDName], "New text.") || files["ref/one.md"] != "one" || files["ref/two.md"] != "2" {
		t.Errorf("version %d: %v %v", v.N, files, err)
	}
	if !slices.Contains(x.Tools, toolMakeImage) {
		t.Errorf("tools: %v", x.Tools)
	}
	if !v.Outside {
		t.Error("a kept file came from outside, and the version does not say so")
	}
	card = answerCard(t, c, a, "yes")
	st.run(context.Background(), ct, toolSaveSkill, map[string]any{"name": `"notes"`, "description": "Use when asked.", "instructions": "Newer.", "files": map[string]any{"ref/one.md": "", "ref/two.md": ""}})
	<-card
	if files, v, err := c.skillFiles(adminID, x.ID, 0); err != nil || v.N != 3 || len(files) != 1 || !v.Outside {
		t.Errorf("files taken out: version %+v %v %v", v, files, err)
	}
}

// With more skills than fit the prompt, only those that match the message are listed: in any alphabet.
func TestSkillShortlistInOtherAlphabets(t *testing.T) {
	var list []*Skill
	for _, n := range strings.Fields("a b c d e f g h i j k l m n o") {
		list = append(list, &Skill{Name: n, Description: "Use for " + n})
	}
	list = append(list, &Skill{Name: "letters", Description: "Когда нужно письмо клиенту"})
	if got := shortlistSkills(list, "напиши письмо"); got[0].Name != "letters" {
		t.Errorf("first is %s", got[0].Name)
	}
}
