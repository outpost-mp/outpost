package main

// Skills page routes (skills.go has the store). Reading a skill is allowed for its owner, for a shared skill and
// for a built-in one; anyone else gets 404, never 403, so ids do not leak. Changing one is for its owner only.
// Uploads take a Claude skill zip, a folder zip with one or more SKILL.md files, a plugin zip (skills/*/SKILL.md)
// or a bare SKILL.md, checked for size, count, paths and text before anything is kept.

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	maxSkillUpload      = 2 << 20 // request body
	maxSkillZipEntries  = 300
	maxSkillZipUnpacked = 4 << 20 // everything read out of one zip
	maxSkillsPerUpload  = 10
)

func (c *Controller) skillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/skills", c.auth(c.handleListSkills))
	mux.HandleFunc("POST /api/skills", c.auth(c.handleNewSkill))
	mux.HandleFunc("POST /api/skills/upload", c.auth(c.handleUploadSkill))
	mux.HandleFunc("GET /api/skills/{id}", c.auth(c.handleGetSkill))
	mux.HandleFunc("GET /api/skills/{id}/download", c.auth(c.handleDownloadSkill))
	mux.HandleFunc("POST /api/skills/{id}", c.auth(c.handleEditSkill))
	mux.HandleFunc("POST /api/skills/{id}/enabled", c.auth(c.handleSkillEnabled))
	mux.HandleFunc("POST /api/skills/{id}/duplicate", c.auth(c.handleDuplicateSkill))
	mux.HandleFunc("DELETE /api/skills/{id}", c.auth(c.handleDeleteSkill))
}

// skillView is a skill as the page shows it.
type skillView struct {
	*Skill
	Mine    bool   `json:"mine"`
	By      string `json:"by"` // "Outpost", "you" or the owner's name
	Enabled bool   `json:"enabled"`
}

func (c *Controller) skillViewFor(uid string, s *Skill, off []string) skillView {
	v := skillView{Skill: s, Mine: !s.Builtin && owns(uid, s.Owner), Enabled: !slices.Contains(off, s.ID)}
	switch {
	case s.Builtin:
		v.By = "Outpost"
	case v.Mine:
		v.By = "you"
	default:
		v.By = "someone else"
		if u := c.currentUser(ownerID(s.Owner)); u != nil {
			v.By = u.Name
		}
	}
	if !v.Mine && !s.Builtin {
		s.Owner = "" // other people's ids are not shown
	}
	return v
}

func (c *Controller) handleListSkills(w http.ResponseWriter, r *http.Request) {
	uid := c.me(r).ID
	off := c.skillsOff(uid)
	out := []skillView{}
	for _, s := range c.skillsFor(uid) {
		out = append(out, c.skillViewFor(uid, s, off))
	}
	writeJSON(w, 200, map[string]any{"skills": out, "on": c.skillsOn(), "tools": skillToolNames,
		"limits": map[string]int{"skills": maxSkillsPerOwner, "files": maxSkillExtra, "file_kb": maxSkillFile >> 10, "skill_md_kb": maxSkillMD >> 10, "total_kb": maxSkillTotal >> 10, "versions": maxSkillVersions}})
}

func (c *Controller) handleGetSkill(w http.ResponseWriter, r *http.Request) {
	uid := c.me(r).ID
	s := c.skillFor(uid, r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("skill")})
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("v"))
	files, ver, err := c.skillFiles(uid, s.ID, n)
	if err != nil {
		writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
		return
	}
	_, warn, _ := skillMetaOf(files[skillMDName])
	writeJSON(w, 200, map[string]any{"skill": c.skillViewFor(uid, s, c.skillsOff(uid)), "version": ver, "files": files, "order": skillFileList(files), "warnings": warn})
}

type skillSaveReq struct {
	Files   map[string]string `json:"files"`
	Rename  string            `json:"rename"`  // new name: the current SKILL.md with its name line changed
	Restore int               `json:"restore"` // an older version to make current again
	Shared  *bool             `json:"shared"`  // admins only, own skills only
}

func (c *Controller) readSkillReq(w http.ResponseWriter, r *http.Request) (*skillSaveReq, bool) {
	var req skillSaveReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSkillUpload)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request (or larger than 2 MB)"})
		return nil, false
	}
	return &req, true
}

func (c *Controller) handleNewSkill(w http.ResponseWriter, r *http.Request) {
	req, ok := c.readSkillReq(w, r)
	if !ok {
		return
	}
	s, warn, err := c.saveSkillVersion(c.me(r).ID, "", req.Files, "written by hand", false)
	if err != nil {
		writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 201, map[string]any{"skill": s, "warnings": warn})
}

// handleEditSkill saves a new version (files), renames, restores an older version or changes sharing.
func (c *Controller) handleEditSkill(w http.ResponseWriter, r *http.Request) {
	me := c.me(r)
	id := r.PathValue("id")
	req, ok := c.readSkillReq(w, r)
	if !ok {
		return
	}
	s := c.skillFor(me.ID, id)
	switch {
	case s == nil:
		writeJSON(w, 404, map[string]string{"error": gone("skill")})
		return
	case s.Builtin || !owns(me.ID, s.Owner):
		writeJSON(w, 403, map[string]string{"error": errSkillNotYours.Error()})
		return
	}
	if req.Shared != nil && req.Files == nil && req.Rename == "" && req.Restore == 0 {
		if err := c.setSkillShared(me.ID, me.isAdmin(), id, *req.Shared); err != nil {
			writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"skill": c.skillFor(me.ID, id)})
		return
	}
	if req.Shared != nil {
		writeJSON(w, 400, map[string]string{"error": "change sharing on its own, not with other changes"})
		return
	}
	// A version written in the editor is the person's own text; a restore or rename keeps where the text came from.
	files, source, outside := req.Files, "edited by hand", false
	switch {
	case req.Restore > 0:
		f, v, err := c.skillFiles(me.ID, id, req.Restore)
		if err != nil {
			writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
			return
		}
		files, source, outside = f, fmt.Sprintf("restored version %d", req.Restore), v.Outside
	case req.Rename != "":
		outside = s.current().Outside
		f, _, err := c.skillFiles(me.ID, id, 0)
		if err != nil {
			writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
			return
		}
		name := strings.ToLower(strings.TrimSpace(req.Rename))
		if !skillNameRe.MatchString(name) {
			writeJSON(w, 400, map[string]string{"error": "a name is lower-case letters, digits and dashes, at most 64 characters"})
			return
		}
		f[skillMDName] = setSkillName(f[skillMDName], name)
		files, source = f, "renamed from "+s.Name
	case files == nil:
		writeJSON(w, 400, map[string]string{"error": "nothing to change: the request names no setting"})
		return
	}
	out, warn, err := c.saveSkillVersion(me.ID, id, files, source, outside)
	if err != nil {
		writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"skill": out, "warnings": warn})
}

func (c *Controller) handleSkillEnabled(w http.ResponseWriter, r *http.Request) {
	uid := c.me(r).ID
	var req struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	s := c.skillFor(uid, r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("skill")})
		return
	}
	c.setSkillOff(uid, s.ID, !req.On)
	writeJSON(w, 200, map[string]bool{"on": req.On})
}

func (c *Controller) handleDuplicateSkill(w http.ResponseWriter, r *http.Request) {
	s, err := c.duplicateSkill(c.me(r).ID, r.PathValue("id"))
	if err != nil {
		writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 201, map[string]any{"skill": s})
}

func (c *Controller) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if builtinSkillByID(id) != nil {
		writeJSON(w, 400, map[string]string{"error": "built-in skills cannot be deleted; turn it off instead"})
		return
	}
	if err := c.deleteSkill(c.me(r).ID, id); err != nil {
		code := skillCode(err)
		if code == 403 {
			code = 404 // someone else's skill: as if it did not exist
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleDownloadSkill(w http.ResponseWriter, r *http.Request) {
	uid := c.me(r).ID
	s := c.skillFor(uid, r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("skill")})
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("v"))
	files, _, err := c.skillFiles(uid, s.ID, n)
	if err != nil {
		writeJSON(w, skillCode(err), map[string]string{"error": err.Error()})
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range skillFileList(files) {
		f, err := zw.Create(s.Name + "/" + p)
		if err == nil {
			_, err = io.WriteString(f, files[p])
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := zw.Close(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+s.Name+`.zip"`)
	w.Write(buf.Bytes())
}

// handleUploadSkill adds the skills in an uploaded zip or SKILL.md. With ?replace=<id> the upload must hold one
// skill, which becomes the next version of that skill of the caller's.
func (c *Controller) handleUploadSkill(w http.ResponseWriter, r *http.Request) {
	uid := c.me(r).ID
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSkillUpload))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "the upload is larger than 2 MB"})
		return
	}
	sets, skipped, err := readSkillUpload(body)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	replace := r.URL.Query().Get("replace")
	if replace != "" {
		if len(sets) != 1 {
			writeJSON(w, 400, map[string]string{"error": "a new version must hold exactly one skill"})
			return
		}
		if s := c.skillFor(uid, replace); s == nil || s.Builtin || !owns(uid, s.Owner) {
			writeJSON(w, 404, map[string]string{"error": gone("skill of yours")})
			return
		}
	}
	var saved []*Skill
	var warn []string
	for _, files := range sets {
		s, wn, err := c.saveSkillVersion(uid, replace, files, "uploaded", true)
		if err != nil {
			name := "a skill"
			if m, _, e := skillMetaOf(files[skillMDName]); e == nil {
				name = m.Name
			}
			warn = append(warn, name+": "+err.Error())
			continue
		}
		saved = append(saved, s)
		warn = append(warn, wn...)
	}
	warn = append(warn, skipped...)
	if len(saved) == 0 {
		writeJSON(w, 400, map[string]any{"error": "nothing was added: " + strings.Join(warn, "; "), "warnings": warn})
		return
	}
	writeJSON(w, 201, map[string]any{"skills": saved, "warnings": warn})
}

// readSkillUpload returns the file sets of every skill in body (a zip or a bare SKILL.md) and the files left out.
func readSkillUpload(body []byte) ([]map[string]string, []string, error) {
	if !bytes.HasPrefix(body, []byte("PK\x03\x04")) {
		if !skillText(string(body)) {
			return nil, nil, fmt.Errorf("upload a .zip of a skill folder or a SKILL.md file")
		}
		return []map[string]string{{skillMDName: string(body)}}, nil, nil
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, nil, fmt.Errorf("the zip cannot be read: %v", err)
	}
	if len(zr.File) > maxSkillZipEntries {
		return nil, nil, fmt.Errorf("the zip has more than %d entries", maxSkillZipEntries)
	}
	// Each SKILL.md marks a skill folder; every other file belongs to the deepest skill folder above it.
	var roots []string
	for _, f := range zr.File {
		f.Name = strings.ReplaceAll(f.Name, "\\", "/") // older Windows zip tools write folders this way
		if path.Base(f.Name) == skillMDName && !f.FileInfo().IsDir() {
			roots = append(roots, path.Dir(f.Name))
		}
	}
	if len(roots) == 0 {
		return nil, nil, fmt.Errorf("the zip has no SKILL.md")
	}
	if len(roots) > maxSkillsPerUpload {
		return nil, nil, fmt.Errorf("the zip holds more than %d skills", maxSkillsPerUpload)
	}
	sets := make([]map[string]string, len(roots))
	for i := range sets {
		sets[i] = map[string]string{}
	}
	var skipped []string
	unpacked := 0
	for _, f := range zr.File {
		name := f.Name
		if f.FileInfo().IsDir() || strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store" {
			continue
		}
		if f.Mode().Type() != 0 { // links and other special files
			skipped = append(skipped, clip(name, 80)+" (not a plain file)")
			continue
		}
		best := -1
		for i, root := range roots {
			if (root == "." || strings.HasPrefix(name, root+"/")) && (best < 0 || len(root) > len(roots[best])) {
				best = i
			}
		}
		if best < 0 {
			continue // outside every skill folder (a plugin's .claude-plugin/plugin.json, a README at the top)
		}
		rel := name
		if roots[best] != "." {
			rel = strings.TrimPrefix(name, roots[best]+"/")
		}
		if f.UncompressedSize64 > maxSkillFile || unpacked+int(f.UncompressedSize64) > maxSkillZipUnpacked {
			skipped = append(skipped, clip(name, 80)+" (too large)")
			continue
		}
		rc, err := f.Open()
		if err != nil {
			skipped = append(skipped, clip(name, 80)+" (cannot be read)")
			continue
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxSkillFile+1))
		rc.Close()
		unpacked += len(b)
		switch {
		case err != nil || len(b) > maxSkillFile:
			skipped = append(skipped, clip(name, 80)+" (too large or damaged)")
		case !skillText(string(b)):
			skipped = append(skipped, clip(name, 80)+" (not a text file)")
		default:
			if _, perr := cleanSkillPath(rel); perr != nil {
				skipped = append(skipped, clip(name, 80)+" (bad name)")
				continue
			}
			sets[best][rel] = string(b)
		}
	}
	return sets, skipped, nil
}
