package main

// What reviewers wrote on a pull request: comments on lines, review summaries and the conversation, from GitHub,
// Gitea, Forgejo and GitLab. All of it is text other people wrote (review_fix.go keeps it marked as that).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	commentLine    = "line"    // on a line of a file
	commentSummary = "summary" // what a review says as a whole
	commentTalk    = "talk"    // in the pull request's conversation
)

type reviewComment struct {
	ID       string        `json:"id"`
	Kind     string        `json:"kind"`
	Author   string        `json:"author"`
	Path     string        `json:"path,omitempty"`
	Line     int           `json:"line,omitempty"`
	Outdated bool          `json:"outdated,omitempty"` // the line has changed since
	Resolved bool          `json:"resolved,omitempty"`
	Asks     bool          `json:"-"` // a review that asks for changes, its author's newest
	Body     string        `json:"body"`
	URL      string        `json:"url,omitempty"`
	At       time.Time     `json:"at"`
	Replies  []reviewReply `json:"replies,omitempty"`
}

type reviewReply struct {
	Author string `json:"author"`
	Body   string `json:"body"`
}

// commentHost is a codeHost that can also tell what reviewers wrote. all is false when some may be missing.
type commentHost interface {
	Comments(ctx context.Context, n int) (list []reviewComment, all bool, err error)
}

var errCommentsUnreadable = errors.New("the repository's host would not show the comments (the project's token needs access to this repository's pull requests)")

const (
	commentPage  = 100
	commentPages = 5 // lists come oldest first: the newest comments must not be the ones left out
)

// pages reads a list page by page, until a short one. all is false when there were more than commentPages.
func pages[T any](size int, one func(page int) ([]T, error)) (list []T, all bool, err error) {
	for n := 1; n <= commentPages; n++ {
		got, err := one(n)
		if err != nil {
			return nil, false, err
		}
		list = append(list, got...)
		if len(got) < size {
			return list, true, nil
		}
	}
	return list, false, nil
}

type ghComment struct {
	ID           int64  `json:"id"`
	InReplyTo    int64  `json:"in_reply_to_id"`
	Body         string `json:"body"`
	Path         string `json:"path"`
	Line         *int   `json:"line"`
	OriginalLine int    `json:"original_line"`
	HTMLURL      string `json:"html_url"`
	User         struct {
		Login string `json:"login"`
	} `json:"user"`
	CreatedAt   time.Time `json:"created_at"`
	SubmittedAt time.Time `json:"submitted_at"` // reviews
	State       string    `json:"state"`        // reviews
}

// asking says by author which review is the one that still asks for changes: only somebody's newest verdict counts, and
// a plain comment is none. The list comes oldest first.
func asking[T any](reviews []T, look func(T) (author string, id int64, state string)) map[int64]bool {
	newest := map[string]int64{}
	for _, r := range reviews {
		author, id, state := look(r)
		switch strings.ToUpper(state) {
		case "CHANGES_REQUESTED", "REQUEST_CHANGES":
			newest[author] = id
		case "APPROVED", "DISMISSED":
			delete(newest, author)
		}
	}
	out := map[int64]bool{}
	for _, id := range newest {
		out[id] = true
	}
	return out
}

func (h githubHost) Comments(ctx context.Context, n int) ([]reviewComment, bool, error) {
	all := true
	read := func(path string) ([]ghComment, error) {
		list, whole, err := pages(commentPage, func(page int) (got []ghComment, err error) {
			status, _, err := h.api(ctx, "GET", fmt.Sprintf("%s?per_page=%d&page=%d", path, commentPage, page), nil, &got)
			if status == 401 || status == 403 || status == 404 {
				return nil, errCommentsUnreadable
			}
			return got, err
		})
		all = all && whole
		return list, err
	}
	num := strconv.Itoa(n)
	lines, err := read("/pulls/" + num + "/comments")
	if err != nil {
		return nil, false, err
	}
	reviews, err := read("/pulls/" + num + "/reviews")
	if err != nil {
		return nil, false, err
	}
	talk, err := read("/issues/" + num + "/comments")
	if err != nil {
		return nil, false, err
	}
	var out []reviewComment
	at := map[int64]int{} // a thread's first comment, in out
	for _, m := range lines {
		if i, ok := at[m.InReplyTo]; ok && m.InReplyTo != 0 {
			out[i].Replies = append(out[i].Replies, reviewReply{m.User.Login, m.Body})
			continue
		}
		c := reviewComment{ID: "line-" + strconv.FormatInt(m.ID, 10), Kind: commentLine, Author: m.User.Login, Path: m.Path, Body: m.Body, URL: m.HTMLURL, At: m.CreatedAt}
		if m.Line != nil {
			c.Line = *m.Line
		} else {
			c.Line, c.Outdated = m.OriginalLine, m.OriginalLine > 0
		}
		at[m.ID] = len(out)
		out = append(out, c)
	}
	resolved := h.resolvedThreads(ctx, n)
	for id, i := range at {
		out[i].Resolved = resolved[id]
	}
	asks := asking(reviews, func(m ghComment) (string, int64, string) { return m.User.Login, m.ID, m.State })
	for _, m := range reviews {
		if strings.TrimSpace(m.Body) != "" || asks[m.ID] {
			out = append(out, reviewComment{ID: "summary-" + strconv.FormatInt(m.ID, 10), Kind: commentSummary, Asks: asks[m.ID], Author: m.User.Login, Body: m.Body, URL: m.HTMLURL, At: m.SubmittedAt})
		}
	}
	for _, m := range talk {
		out = append(out, reviewComment{ID: "talk-" + strconv.FormatInt(m.ID, 10), Kind: commentTalk, Author: m.User.Login, Body: m.Body, URL: m.HTMLURL, At: m.CreatedAt})
	}
	return out, all, nil
}

// resolvedThreads says which review threads are marked as resolved, by the number of their first comment. GitHub
// tells this only through GraphQL; where the token cannot ask it, no comment is shown as resolved.
func (h githubHost) resolvedThreads(ctx context.Context, n int) map[int64]bool {
	owner, name, _ := strings.Cut(h.repo, "/")
	query, err := json.Marshal(map[string]any{
		"query":     "query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){pullRequest(number:$n){reviewThreads(first:100){nodes{isResolved comments(first:1){nodes{databaseId}}}}}}}",
		"variables": map[string]any{"o": owner, "r": name, "n": n},
	})
	if err != nil {
		return nil
	}
	b, status, err := ghDo(ctx, "POST", githubAPI()+"/graphql", h.token, "application/vnd.github+json", query, 4<<20)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var ans struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads struct {
						Nodes []struct {
							IsResolved bool
							Comments   struct{ Nodes []struct{ DatabaseID int64 } }
						}
					}
				}
			}
		}
	}
	if json.Unmarshal(b, &ans) != nil {
		return nil
	}
	out := map[int64]bool{}
	for _, t := range ans.Data.Repository.PullRequest.ReviewThreads.Nodes {
		if len(t.Comments.Nodes) > 0 {
			out[t.Comments.Nodes[0].DatabaseID] = t.IsResolved
		}
	}
	return out
}

// Comments reads them from GitLab, Gitea or Forgejo.
func (h forgeHost) Comments(ctx context.Context, n int) ([]reviewComment, bool, error) {
	pr, err := h.Pull(ctx, n)
	if err != nil {
		return nil, false, err
	}
	if h.gitlab() {
		return h.discussions(ctx, n, pr.URL)
	}
	return h.giteaComments(ctx, n)
}

type glNote struct {
	ID         int64  `json:"id"`
	Body       string `json:"body"`
	System     bool   `json:"system"` // "added 2 commits" and the like
	Resolvable bool   `json:"resolvable"`
	Resolved   bool   `json:"resolved"`
	Author     struct {
		Username string `json:"username"`
	} `json:"author"`
	Position *struct {
		NewPath string `json:"new_path"`
		NewLine int    `json:"new_line"`
		OldPath string `json:"old_path"`
		OldLine int    `json:"old_line"`
	} `json:"position"`
	CreatedAt time.Time `json:"created_at"`
}

func (h forgeHost) discussions(ctx context.Context, n int, page string) ([]reviewComment, bool, error) {
	type discussion struct {
		Notes []glNote `json:"notes"`
	}
	list, all, err := pages(commentPage, func(at int) (got []discussion, err error) {
		err = h.read(ctx, fmt.Sprintf("%s/%d/discussions?per_page=%d&page=%d", h.pullsAPI(), n, commentPage, at), errCommentsUnreadable, &got)
		return got, err
	})
	if err != nil {
		return nil, false, err
	}
	var out []reviewComment
	for _, d := range list {
		notes := slices.DeleteFunc(d.Notes, func(m glNote) bool { return m.System })
		if len(notes) == 0 {
			continue
		}
		m := notes[0]
		c := reviewComment{ID: "note-" + strconv.FormatInt(m.ID, 10), Kind: commentTalk, Author: m.Author.Username, Body: m.Body, At: m.CreatedAt, Resolved: m.Resolvable && m.Resolved,
			Asks: m.Resolvable && !m.Resolved}
		if page != "" {
			c.URL = fmt.Sprintf("%s#note_%d", page, m.ID)
		}
		if at := m.Position; at != nil {
			c.Kind, c.Path, c.Line = commentLine, at.NewPath, at.NewLine
			if c.Line == 0 {
				c.Path, c.Line = firstNonEmpty(at.OldPath, at.NewPath), at.OldLine
			}
		}
		for _, r := range notes[1:] {
			c.Replies = append(c.Replies, reviewReply{r.Author.Username, r.Body})
		}
		out = append(out, c)
	}
	return out, all, nil
}

// maxReviewsRead bounds the requests for one look: Gitea lists a review's line comments only review by review.
const maxReviewsRead = 20

type giteaComment struct {
	ID               int64  `json:"id"`
	Body             string `json:"body"`
	Path             string `json:"path"`
	Position         int    `json:"position"`
	OriginalPosition int    `json:"original_position"`
	HTMLURL          string `json:"html_url"`
	CommentsCount    int    `json:"comments_count"` // reviews
	State            string `json:"state"`          // reviews
	Dismissed        bool   `json:"dismissed"`      // reviews
	User             struct {
		Login string `json:"login"`
	} `json:"user"`
	Resolver    *struct{} `json:"resolver"`
	CreatedAt   time.Time `json:"created_at"`
	SubmittedAt time.Time `json:"submitted_at"`
}

func (h forgeHost) giteaComments(ctx context.Context, n int) ([]reviewComment, bool, error) {
	const page = 50 // as many as Gitea gives unless its admin allows more
	// Gitea pages a pull request's reviews, not a review's comments or the conversation.
	read := func(rawURL string) (list []giteaComment, err error) {
		err = h.read(ctx, rawURL, errCommentsUnreadable, &list)
		return list, err
	}
	pull := h.pullsAPI() + "/" + strconv.Itoa(n)
	reviews, all, err := pages(page, func(at int) ([]giteaComment, error) {
		return read(fmt.Sprintf("%s/reviews?limit=%d&page=%d", pull, page, at))
	})
	if err != nil {
		return nil, false, err
	}
	talk, err := read(fmt.Sprintf("%s/issues/%d/comments", h.src.repoAPI(), n))
	if err != nil {
		return nil, false, err
	}
	var out []reviewComment
	asked := 0
	asks := asking(reviews, func(m giteaComment) (string, int64, string) {
		if m.Dismissed {
			return m.User.Login, m.ID, "DISMISSED"
		}
		return m.User.Login, m.ID, m.State
	})
	for _, r := range slices.Backward(reviews) { // the newest first, should there be too many
		if strings.TrimSpace(r.Body) != "" || asks[r.ID] {
			out = append(out, reviewComment{ID: "summary-" + strconv.FormatInt(r.ID, 10), Kind: commentSummary, Asks: asks[r.ID], Author: r.User.Login, Body: r.Body, URL: r.HTMLURL, At: r.SubmittedAt})
		}
		if r.CommentsCount == 0 {
			continue
		}
		if asked++; asked > maxReviewsRead {
			all = false
			continue
		}
		lines, err := read(fmt.Sprintf("%s/reviews/%d/comments", pull, r.ID))
		if err != nil {
			return nil, false, err
		}
		for _, m := range lines {
			c := reviewComment{ID: "line-" + strconv.FormatInt(m.ID, 10), Kind: commentLine, Author: m.User.Login, Path: m.Path, Line: m.Position, Body: m.Body, URL: m.HTMLURL, At: m.CreatedAt, Resolved: m.Resolver != nil}
			if c.Line == 0 {
				c.Line = m.OriginalPosition
			}
			out = append(out, c)
		}
	}
	for _, m := range talk {
		out = append(out, reviewComment{ID: "talk-" + strconv.FormatInt(m.ID, 10), Kind: commentTalk, Author: m.User.Login, Body: m.Body, URL: m.HTMLURL, At: m.CreatedAt})
	}
	return out, all, nil
}
