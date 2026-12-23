// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// OwnerSourceRequests is what the owner and the maintainers of an article see of its open
// Request sources cases (1.8): the banner, the moderators' notes and the flagged passages.
//
// It must never carry anything about the reporters, the case or the moderator: no names, no
// number of reports, no explanations, no reporter or admin note, no reason, no ids.
type OwnerSourceRequests struct {
	Requests     []*OwnerSourceRequest // nearest deadline first
	DeadlineUnix timeutil.TimeStamp    // the nearest deadline
	Sourced      int                   // over all the requests: "0 of 2 flagged claims sourced"
	Total        int
}

// OwnerSourceRequest is one request for sources, on one part of the article.
type OwnerSourceRequest struct {
	Part         ArticlePart
	PartGone     bool   // the part isn't in the article now: its heading was removed or renamed
	Note         string // the moderators' note: plain text, never rendered as Markdown
	NoteUnix     timeutil.TimeStamp
	DeadlineUnix timeutil.TimeStamp // the end of the last day
	Overdue      bool
	Sourced      int
	Passages     []*OwnerPassage // in article order when reported, quote-only ones first; never empty
}

// OwnerPassage is one flagged claim.
type OwnerPassage struct {
	// Quote is the passage's text when it was reported: plain text. It is "" when the request is
	// about the part itself, and when a quote the reporter sent can't be found in the article
	// they reported.
	Quote string
	// Range is the passage's data-source-range in the article shown, or "" when it can't be
	// told which block it is.
	Range   string
	Changed bool // the passage was edited, or is gone, since it was reported
	Sourced bool // the moderator accepted a source for it
}

// FindOwnerSourceRequests returns the article's open requests for sources, or nil when it has
// none. The caller has checked that the viewer is the article's owner or an accepted
// maintainer. raw is the README being shown, to find the passages in; nil when it can't be
// shown, and then no passage is located.
func FindOwnerSourceRequests(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, raw []byte) (*OwnerSourceRequests, error) {
	cases, err := moderation_model.FindOpenCasesByTargetRepo(ctx, repo.ID)
	if err != nil {
		return nil, fmt.Errorf("find the article's cases: %w", err)
	}
	var out *OwnerSourceRequests
	var finder *passageFinder
	for _, c := range cases {
		// decided once at least: most open cases aren't, and need no other query
		if c.Decision != moderation_model.DecisionSourcesRequested && c.Decision != moderation_model.DecisionEscalated {
			continue
		}
		audit, err := moderation_model.FindAuditByCase(ctx, c.IssueID)
		if err != nil {
			return nil, fmt.Errorf("find case audit: %w", err)
		}
		if !sourcesRequested(c, audit) {
			continue
		}
		if out == nil {
			out = &OwnerSourceRequests{}
			finder = newPassageFinder(ctx, gitRepo, raw)
		}
		r, err := ownerSourceRequest(ctx, c, audit, finder)
		if err != nil {
			return nil, fmt.Errorf("case %d: %w", c.IssueID, err)
		}
		out.Requests = append(out.Requests, r)
		out.Sourced += r.Sourced
		out.Total += len(r.Passages)
	}
	if out == nil {
		return nil, nil
	}
	slices.SortStableFunc(out.Requests, func(a, b *OwnerSourceRequest) int { return cmp.Compare(a.DeadlineUnix, b.DeadlineUnix) })
	out.DeadlineUnix = out.Requests[0].DeadlineUnix
	return out, nil
}

func ownerSourceRequest(ctx context.Context, c *moderation_model.Case, audit []*moderation_model.Audit, finder *passageFinder) (*OwnerSourceRequest, error) {
	issue, err := issues_model.GetIssueByID(ctx, c.IssueID)
	if err != nil {
		return nil, fmt.Errorf("get case issue: %w", err)
	}
	r := &OwnerSourceRequest{
		Part:         reportedPart(c.SectionAnchor, c.SectionTitle),
		DeadlineUnix: issue.DeadlineUnix,
		Overdue:      issue.DeadlineUnix > 0 && issue.DeadlineUnix <= timeutil.TimeStampNow(),
	}
	if finder.now != nil {
		_, ok := finder.now.lines.part(c.SectionAnchor)
		r.PartGone = !ok
	}
	// Request sources' own comment, not the latest decision's: an escalation has its own, whose
	// note is for the site admin.
	for _, a := range slices.Backward(audit) {
		if a.Action != moderation_model.AuditDecided || a.Summary != moderation_model.DecisionSourcesRequested {
			continue
		}
		comment, err := issues_model.GetCommentByID(ctx, a.CommentID)
		if err != nil && !issues_model.IsErrCommentNotExist(err) {
			return nil, fmt.Errorf("get decision comment: %w", err)
		} else if err == nil {
			r.Note, r.NoteUnix = comment.Content, comment.CreatedUnix
		}
		break
	}

	blocks, err := moderation_model.ParseFlaggedBlocks(c.FlaggedBlocks)
	if err != nil {
		return nil, fmt.Errorf("decode flagged blocks: %w", err)
	}
	subs, err := moderation_model.FindSubmissionsByCase(ctx, c.IssueID)
	if err != nil {
		return nil, fmt.Errorf("find case submissions: %w", err)
	}
	subByID := make(map[int64]*moderation_model.Submission, len(subs))
	for _, s := range subs {
		subByID[s.ID] = s
	}
	seen := make(map[claimKey]*OwnerPassage, len(blocks))
	for _, b := range blocks {
		p, err := finder.find(b, subByID[b.SubmissionID])
		if err != nil {
			return nil, err
		}
		// Two reporters can have quoted the same passage: it is one claim to source, or the
		// total would tell the owner how many reports there are.
		key := claimKeyOf(b, p.Range)
		if same := seen[key]; same != nil {
			same.Sourced = same.Sourced || p.Sourced
			continue
		}
		seen[key] = p
		r.Passages = append(r.Passages, p)
	}
	for _, p := range r.Passages {
		if p.Sourced {
			r.Sourced++
		}
	}
	return r, nil
}

// claimKey tells flagged claims apart. It is made from the stored block, not from what the owner
// sees: a withheld quote still tells two claims apart. It never leaves this file.
type claimKey struct {
	rng, quote string
	// for a passage that can't be located: where it was
	section    string
	start, end int64
}

func claimKeyOf(b moderation_model.FlaggedBlock, rng string) claimKey {
	if rng != "" {
		return claimKey{rng: rng, quote: b.Quote}
	}
	return claimKey{quote: b.Quote, section: b.SectionAnchor, start: b.SourceStart, end: b.SourceEnd}
}

// articleRevision is a README parsed for finding passages: its text after end-of-line
// normalisation, which the source ranges count in, its lines and its blocks.
type articleRevision struct {
	text   string
	lines  *articleLines
	blocks []markdown.SourceBlock
	plain  string // plainText of the text
}

func newArticleRevision(ctx context.Context, raw []byte) *articleRevision {
	text := string(util.NormalizeEOL(raw))
	blocks := markdown.SourceBlocks(ctx, raw)
	return &articleRevision{text: text, blocks: blocks, lines: newArticleLines(raw, blocks), plain: plainText(text)}
}

// markdownMarks drops the marks that a rendered quote doesn't have: emphasis, code, and the
// pipes of a table, whose cells are the usual quote-only passages.
var markdownMarks = strings.NewReplacer("*", "", "_", "", "`", "", "|", " ")

func plainText(s string) string {
	return strings.Join(strings.Fields(markdownMarks.Replace(s)), " ")
}

// says reports whether the README has the quoted text. A quote that runs over other Markdown,
// such as a link, isn't found.
func (r *articleRevision) says(quote string) bool {
	quote = plainText(quote)
	return quote != "" && strings.Contains(r.plain, quote)
}

// passageFinder finds passages reported at earlier revisions in the article shown. It reads
// each revision, and compares it with the article shown, once.
type passageFinder struct {
	ctx      context.Context
	gitRepo  *git.Repository
	now      *articleRevision // the article shown; nil when it can't be
	reported map[string]*articleRevision
	moved    map[string]map[int]int // by revision: the line numbers of its untouched lines now
}

func newPassageFinder(ctx context.Context, gitRepo *git.Repository, raw []byte) *passageFinder {
	f := &passageFinder{ctx: ctx, gitRepo: gitRepo, reported: map[string]*articleRevision{}, moved: map[string]map[int]int{}}
	if raw != nil {
		f.now = newArticleRevision(ctx, raw)
	}
	return f
}

// revision returns the README at a commit, or nil when it can't be read anymore.
func (f *passageFinder) revision(sha string) (*articleRevision, error) {
	if r, ok := f.reported[sha]; ok {
		return r, nil
	}
	raw, ok, err := readArticleRevision(f.gitRepo, sha)
	if err != nil {
		return nil, err
	}
	var r *articleRevision
	if ok {
		r = newArticleRevision(f.ctx, raw)
	}
	f.reported[sha] = r
	return r, nil
}

// find returns the flagged block for the owner. sub is the submission it comes from, nil for a
// block that flags the case's part.
func (f *passageFinder) find(b moderation_model.FlaggedBlock, sub *moderation_model.Submission) (*OwnerPassage, error) {
	p := &OwnerPassage{Sourced: b.Sourced}
	if sub == nil || !isPassage(sub) {
		return p, nil
	}
	if sub.AnchorStatus == moderation_model.AnchorExact {
		p.Quote = b.Quote // the server's own, from the block
		if f.now == nil {
			return p, nil
		}
	}
	was, err := f.revision(sub.CommitSHA)
	if err != nil {
		return nil, err
	}
	if sub.AnchorStatus == moderation_model.AnchorQuoteOnly {
		// The browser sent this text and nothing checked it: the owner sees it only if the
		// article has it, or a reporter could write to them here.
		if was == nil || !was.says(b.Quote) {
			return p, nil
		}
		p.Quote = b.Quote
		p.Changed = f.now != nil && !f.now.says(b.Quote)
		return p, nil
	}
	block, unchanged := f.locate(b, sub.CommitSHA, was)
	p.Changed = !unchanged
	if block != nil {
		p.Range = strconv.Itoa(block.Start) + "-" + strconv.Itoa(block.End)
	}
	return p, nil
}

// locate finds the block of the article shown that an exact passage is in now, and whether its
// text is unchanged. It returns nil rather than guess: a passage is then shown as changed, never
// marked on the wrong text.
func (f *passageFinder) locate(b moderation_model.FlaggedBlock, sha string, was *articleRevision) (block *markdown.SourceBlock, unchanged bool) {
	if was == nil {
		return nil, false
	}
	start, end := int(b.SourceStart), int(b.SourceEnd)
	old, ok := markdown.FindSourceRange(was.blocks, len(was.text), start, end)
	if !ok {
		return nil, false
	}
	if block := f.shifted(sha, was, start, end); block != nil {
		return block, true
	}
	// find looks for the one block that matches now. When another block of the reported README
	// matched too, the one left can be that one, which nobody flagged.
	find := func(match func(r *articleRevision, n *markdown.SourceBlock) bool) *markdown.SourceBlock {
		for i := range was.blocks {
			o := &was.blocks[i]
			// the blocks around or inside the passage have its words too
			apart := o.End <= start || end <= o.Start
			if apart && match(was, o) {
				return nil
			}
		}
		return f.only(b.SectionAnchor, func(n *markdown.SourceBlock) bool { return match(f.now, n) })
	}
	text := was.text[start:end]
	if block := find(func(r *articleRevision, n *markdown.SourceBlock) bool {
		return n.Kind == old.Kind && r.text[n.Start:n.End] == text
	}); block != nil {
		return block, true
	}
	if b.Quote == "" {
		return nil, false
	}
	// The same words with other Markdown, such as a footnote added to them.
	if block := find(func(_ *articleRevision, n *markdown.SourceBlock) bool { return n.Quote == b.Quote }); block != nil {
		return block, false
	}
	// The same words with more after them, such as a link to the source. A short quote could be
	// in any block.
	words := strings.TrimRight(b.Quote, " .!?")
	if utf8.RuneCountInString(words) < minContainedQuote {
		return nil, false
	}
	return find(func(_ *articleRevision, n *markdown.SourceBlock) bool { return strings.Contains(n.Quote, words) }), false
}

// minContainedQuote is the shortest quote, in characters, looked for inside a longer block.
const minContainedQuote = 20

// shifted returns the block a range became when all its lines are untouched and still together.
func (f *passageFinder) shifted(sha string, was *articleRevision, start, end int) *markdown.SourceBlock {
	moved, ok := f.moved[sha]
	if !ok {
		moved = map[int]int{}
		before, _ := was.lines.part(moderation_model.SectionWholeArticle)
		after, _ := f.now.lines.part(moderation_model.SectionWholeArticle)
		for _, l := range alignLines(before, after) {
			if l.Op == DiffEqual {
				moved[l.Old] = l.New
			}
		}
		f.moved[sha] = moved
	}
	first, last := was.lines.lineOf(start), was.lines.lineOf(end-1)
	to, ok := moved[first]
	if !ok {
		return nil
	}
	for n := first + 1; n <= last; n++ {
		if moved[n] != to+n-first {
			return nil
		}
	}
	shift := f.now.lines.lineStart[to-1] - was.lines.lineStart[first-1]
	block, _ := markdown.FindSourceRange(f.now.blocks, len(f.now.text), start+shift, end+shift)
	return block
}

// only returns the one block that matches, or the one that does in the section when several do;
// nil when that leaves none or more than one. A list item and the item it is in can both match:
// the inner one is the passage.
func (f *passageFinder) only(section string, match func(*markdown.SourceBlock) bool) *markdown.SourceBlock {
	var found []*markdown.SourceBlock
	for i := range f.now.blocks {
		if b := &f.now.blocks[i]; match(b) {
			found = append(found, b)
		}
	}
	all := slices.Clone(found)
	found = slices.DeleteFunc(found, func(b *markdown.SourceBlock) bool {
		return slices.ContainsFunc(all, func(o *markdown.SourceBlock) bool {
			return o != b && b.Start <= o.Start && o.End <= b.End && o.End-o.Start < b.End-b.Start
		})
	})
	if len(found) > 1 {
		found = slices.DeleteFunc(found, func(b *markdown.SourceBlock) bool { return b.SectionAnchor != section })
	}
	if len(found) != 1 {
		return nil
	}
	return found[0]
}
