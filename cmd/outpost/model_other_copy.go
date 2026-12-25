package main

// A node's copy of a model is known by its name. When a model is removed from the library, the nodes keep their
// copies; when another file is then added under the same name, those copies are of the wrong file.

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// filesDiffer says whether a node's copy (its manifest's files) is certainly not the library's: a file is missing, or
// has another size or checksum. What either side does not know, such as the files of a node with an older Outpost or a
// checksum that was not published, is no difference.
func filesDiffer(lib, node []ModelFile) bool {
	if len(lib) == 0 || len(node) == 0 {
		return false
	}
	have := map[string]ModelFile{}
	for _, f := range node {
		have[f.Path] = f
	}
	for _, f := range lib {
		h, ok := have[f.Path]
		switch {
		case !ok:
			return true
		case f.Bytes > 0 && h.Bytes > 0 && f.Bytes != h.Bytes:
			return true
		case len(f.SHA256) == 64 && len(h.SHA256) == 64 && !strings.EqualFold(f.SHA256, h.SHA256):
			return true
		}
	}
	return false
}

// filesChange is called before m gets files. When a model that is in the library already changes (its publisher put up a
// new version), copies of the version before stay good: no node is made to download it again.
func (m *ModelRec) filesChange(files []ModelFile) {
	if filesDiffer(files, m.Files) {
		m.CheckCopies = false
	}
}

// storedOn is the node's copy of a model, by name, or nil.
func storedOn(n *NodeRec, name string) *ModelInfo {
	if n == nil || n.Hello == nil {
		return nil
	}
	for i := range n.Hello.Models {
		if n.Hello.Models[i].Name == name {
			return &n.Hello.Models[i]
		}
	}
	return nil
}

// nodeHoldsLocked says whether a node has a copy of m, and not of another model that had its name. c.mu must be held.
func (c *Controller) nodeHoldsLocked(id string, m *ModelRec) bool {
	mi := storedOn(c.nodes[id], m.Name)
	return mi != nil && !(m.CheckCopies && filesDiffer(m.Files, mi.Files))
}

func (c *Controller) nodeHolds(id string, m *ModelRec) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nodeHoldsLocked(id, m)
}

// dropOtherCopy deletes a node's copy of another file under m's name, so that m's own is copied there. A push alone does
// not do that: a node takes a model it has a manifest for as done.
func (c *Controller) dropOtherCopy(ctx context.Context, id string, m *ModelRec) error {
	c.mu.Lock()
	other := storedOn(c.nodes[id], m.Name) != nil && !c.nodeHoldsLocked(id, m)
	stuck := m.Storage == "direct" && c.settings.LocalOnly // it could not be downloaded again: what is there stays
	off, share := m.Offline, m.Share
	c.mu.Unlock()
	if !other || stuck {
		return nil
	}
	if off {
		return fmt.Errorf("%s is kept in the network folder %s, which is not responding; check that the share is mounted on the controller", m.Name, c.shareName(share))
	}
	nc, err := c.nodeConnSoon(ctx, id)
	if err != nil {
		return err
	}
	label := c.nodeLabel(id)
	log.Printf("%s has another file under the name %s, from a model that was removed from the library: replacing it", label, m.Name)
	c.setNodeOp(id, OpStatus{Op: "model.remove", Target: m.Name, State: "removing"})
	if err := nc.send("model.remove", ModelRemove{Name: m.Name}); err != nil {
		return err
	}
	if err := c.waitNodeOp(ctx, id, "model.remove", m.Name, chatRemoveTimeout); err != nil {
		return fmt.Errorf("%s still has an older file called %s, which must go before the new one is copied: %w", label, m.Name, err)
	}
	for end := time.Now().Add(20 * time.Second); ; { // the node says "done" first, and then what it still has
		woke := c.opWake.wait()
		c.mu.Lock()
		gone := storedOn(c.nodes[id], m.Name) == nil
		c.mu.Unlock()
		if gone {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("%s removed the older file called %s but still lists it: try the load again", label, m.Name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-woke:
		case <-time.After(200 * time.Millisecond):
		}
	}
}
