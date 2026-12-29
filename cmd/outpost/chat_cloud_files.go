package main

// The attached documents and pictures of a project conversation that a paid model answers. The nodes get them with the
// history (chatHistoryDocs); a cloud planner is given one transcript instead (projectChatTranscript), so they are
// collected here and put into it. What does not go is said under the answer (ProjectChatMsg.Held).

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"outpost/internal/llm"
)

// cloudDocChars is the most document text one paid answer is given, over all messages: the whole of one document.
const cloudDocChars = maxDocText

// attachment is what one message of the conversation had attached.
type attachment struct {
	docs   []attDoc
	images []llmImage // none for a message older than the newest chatHistoryImages
	older  int        // pictures left out because newer ones took the places
}

type attDoc struct {
	info DocInfo
	text string
}

// attachments reads what the person attached, by message id. ch.mu must not be held.
func (ch *Chat) attachments() map[string]*attachment {
	ch.mu.Lock()
	msgs := append([]ChatMsg(nil), ch.Messages...)
	ch.mu.Unlock()
	out := map[string]*attachment{}
	left := chatHistoryImages
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "user" || len(m.Docs)+len(m.Images) == 0 {
			continue
		}
		a := &attachment{}
		for _, d := range m.Docs {
			a.docs = append(a.docs, attDoc{d, ch.docText(d)})
		}
		for j := len(m.Images) - 1; j >= 0; j-- {
			if left == 0 {
				a.older++
				continue
			}
			if img, ok := parseDataURI(ch.imageURI(m.Images[j])); ok {
				a.images = append([]llmImage{img}, a.images...)
				left--
			}
		}
		out[m.ID] = a
	}
	return out
}

func parseDataURI(u string) (llmImage, bool) {
	media, b64, ok := strings.Cut(strings.TrimPrefix(u, "data:"), ";base64,")
	return llmImage{Media: media, B64: b64}, ok && b64 != ""
}

// cloudFiles is what goes to the paid model of the attachments: text to put after each message, the pictures, and the
// line for the person about anything that stayed behind.
type cloudFiles struct {
	after  map[string]string // by message id
	images []llmImage        // in the order of the messages
	chars  int               // document text in after
	held   []string
}

func (f *cloudFiles) note() string { return strings.Join(f.held, " ") }

// prepareCloudFiles picks what of att goes along with the transcript of msgs, which starts at message from. The
// newest documents are served first, up to room characters; noPictures is why the model takes no pictures ("" if it
// does).
func prepareCloudFiles(msgs []ProjectChatMsg, from int, att map[string]*attachment, room int, noPictures string) cloudFiles {
	f := cloudFiles{after: map[string]string{}}
	var cut, gone []string
	pics, unseen := map[string][]llmImage{}, 0
	for i := len(msgs) - 1; i >= 0; i-- {
		a := att[msgs[i].ID]
		if a == nil {
			continue
		}
		if i < from {
			for _, d := range a.docs {
				gone = append(gone, d.info.Name)
			}
			if len(a.images) > 0 {
				gone = append(gone, "an earlier picture")
			}
			continue
		}
		var b strings.Builder
		for _, d := range a.docs {
			text := d.text
			if len(text) > room {
				if room < 2000 {
					gone = append(gone, d.info.Name)
					continue
				}
				n := room
				for n > 0 && !utf8.RuneStart(text[n]) {
					n--
				}
				text = text[:n] + "\n…[cut here: the rest was not sent. Say so if the answer needs the part that was cut.]"
				cut = append(cut, d.info.Name)
				room = 0
			} else {
				room -= len(text)
			}
			f.chars += len(text)
			b.WriteString("\n\n" + docBlock(d.info, text))
		}
		unseen += a.older
		if len(a.images) > 0 {
			if noPictures != "" {
				unseen += len(a.images)
			} else {
				pics[msgs[i].ID] = a.images
			}
		}
		if s := b.String(); s != "" {
			f.after[msgs[i].ID] = s
		}
	}
	for i := from; i < len(msgs); i++ {
		for _, img := range pics[msgs[i].ID] {
			f.images = append(f.images, img)
			f.after[msgs[i].ID] += fmt.Sprintf("\n\n(Attached picture %d is this message's.)", len(f.images))
		}
	}
	if len(cut) > 0 {
		f.held = append(f.held, "Only the start of "+strings.Join(cut, ", ")+" was sent to the model: the rest is too long.")
	}
	if len(gone) > 0 {
		f.held = append(f.held, "Not sent to the model: "+strings.Join(gone, ", ")+" (too long, or too far back in the conversation). Attach it again if the answer needs it.")
	}
	if noPictures != "" && unseen > 0 {
		f.held = append(f.held, noPictures)
	}
	return f
}

// cloudDocRoom is how much document text a paid model is given: less for an OpenRouter model with a small context.
func cloudDocRoom(planner, model, orModel string) int {
	switch {
	case planner == "openrouter":
		if base, changed := llm.OpenRouterBaseModel(orModel); changed {
			orModel = base
		}
		if m := openRouterCatalog().Get(orModel); m != nil && m.Ctx > 0 {
			return min(cloudDocChars, m.Ctx*2) // about half of its context
		}
	case strings.Contains(model, "haiku"):
		return cloudDocChars / 2 // the smallest context of the Claude models
	}
	return cloudDocChars
}

// pictureCheck refuses a picture that whoever answers cannot read: pref is the choice in the message box, projectID the
// conversation's project ("" for none). A paid model picked there, or the project's own paid planner, is not a node.
func (c *Controller) pictureCheck(pref, projectID, uid string) error {
	p := c.getProject(projectID)
	if p != nil && pref == chatPlanner {
		var cloud bool
		if pref, cloud = c.resolveProjectPlanner(p, uid); cloud {
			planner, _, orModel, _, err := c.projectPlanner(p, uid)
			if err != nil {
				return nil // the answer says what is wrong with the planner
			}
			return c.checkPlannerVision(planner, orModel)
		}
	}
	if p != nil && isCloudNode(pref) {
		planner, _, orModel, _, err := c.pickedPlanner(parseCloudPick(pref), uid)
		if err != nil {
			return nil
		}
		return c.checkPlannerVision(planner, orModel)
	}
	// Auto may still get a vision model: from a node that allows switching, or, after one question, from a node
	// that could be allowed to (chatSwitch asks).
	if !c.anyVisionNode(pref) && !c.visionNodeComing(pref) && !(pref == "auto" && (c.anySwitchNode() || c.canOfferSwitch(needVision))) {
		return errNoVisionChat
	}
	return nil
}
