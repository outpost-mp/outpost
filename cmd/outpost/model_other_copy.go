package main

// A node's copy of a model is known by its name. When a model is removed from the library, the nodes keep their
// copies; when another file is then added under the same name, those copies are of the wrong file.

import (
	"context"
	"errors"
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
// new version), copies of the version before stay good: no node is made to download it again. What was read from the old
// file's header goes; fillModelShape, which every caller starts, reads the new one.
func (m *ModelRec) filesChange(files []ModelFile) {
	if filesDiffer(files, m.Files) {
		m.CheckCopies, m.Shape = false, nil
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

// otherCopyLocked says whether loading m on a node takes the deletion of another file there. That file may be the only
// copy there is, so only a load that a person started for that node does it (byHandKey). c.mu must be held.
func (c *Controller) otherCopyLocked(id string, m *ModelRec) bool {
	if m == nil || storedOn(c.nodes[id], m.Name) == nil || c.nodeHoldsLocked(id, m) {
		return false
	}
	return m.Storage != "direct" || !c.settings.LocalOnly // else it could not be downloaded again: what is there stays
}

// byHandKey marks the context of a load that a person started for one node (handleLoadModel).
type byHandKey struct{}

// holdsOther is planOnNodeFilter's reason for a node that automatic loads leave alone (otherCopyLocked).
const holdsOther = "the node has another file under that model's name (load the model there by hand to replace it, or delete that copy)"

func otherCopyErr(node, model string) error {
	return fmt.Errorf("%s has another file under the name %s, from a model that was removed from the library. Load %s there by hand to replace it, or delete that copy from the node", node, model, model)
}

// roomForOtherLocked says why m would not fit on a node once the other file is gone, or "": then that file is deleted for
// nothing. Free space that is not known is left to the node to judge. c.mu must be held.
func (c *Controller) roomForOtherLocked(id string, m *ModelRec) string {
	n := c.nodes[id]
	free, loaded, keep, caches := n.Hello.ModelsFreeBytes, "", int64(0), int64(0)
	if hb := c.peekLiveLocked(id).hb; hb != nil {
		loaded = hb.LoadedModel
		if hb.Storage != nil {
			keep = int64(min(hb.Storage.DiskTotal/50, 512<<20)) // diskKeep, which the node goes by
			free = max(free, hb.Storage.DiskFree)               // the hello may be from before something was deleted
			caches = hb.Storage.ChatCaches                      // these go for a model whatever the settings (makeRoom, makeRoomUnderLimit)
		}
	}
	if free == 0 {
		return ""
	}
	frees := func(on bool) (total int64) { // what the node may remove by itself to make room
		if on {
			names, direct, _ := c.reclaimableLocked(n, m.Name)
			for _, name := range append(names, direct...) {
				if name != loaded {
					total += storedOn(n, name).Bytes
				}
			}
		}
		return total
	}
	old, need := storedOn(n, m.Name).Bytes, totalBytes(m.Files)
	have := int64(free) - keep + old + caches + frees(!c.settings.AutoFreeOff)
	if _, _, limited := c.storageRoom(id, n); limited {
		room := int64(n.StorageLimitGB*(1<<30)) - c.peekLiveLocked(id).hb.Storage.Total // below 0 when over the limit: that much must go first
		have = min(have, room+old+caches+frees(n.StorageFull != "refuse"))
	}
	if need <= have {
		return ""
	}
	return fmt.Sprintf("%s has an older file called %s, and there is no room for the new one even without it (it needs %s, there would be %s): nothing was deleted. Free disk space on the node first", c.nodeLabelLocked(id), m.Name, humanBytes(need), humanBytes(max(have, 0)))
}

// dropOtherCopy deletes a node's copy of another file under m's name, so that m's own is copied there. A push alone does
// not do that: a node takes a model it has a manifest for as done.
func (c *Controller) dropOtherCopy(ctx context.Context, id string, m *ModelRec) error {
	c.mu.Lock()
	other := c.otherCopyLocked(id, m)
	off, share := m.Offline, m.Share
	full := ""
	if other {
		full = c.roomForOtherLocked(id, m)
	}
	c.mu.Unlock()
	if !other {
		return nil
	}
	if byHand, _ := ctx.Value(byHandKey{}).(bool); !byHand {
		return otherCopyErr(c.nodeLabel(id), m.Name)
	}
	if off {
		return fmt.Errorf("%s is kept in the network folder %s, which is not responding; check that the share is mounted on the controller", m.Name, c.shareName(share))
	}
	if full != "" {
		return errors.New(full)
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
