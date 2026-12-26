// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// locateIn finds the block of was whose text starts with start in the article now.
func locateIn(t *testing.T, was, now, start string) (text string, p *OwnerPassage) {
	t.Helper()
	ctx := t.Context()
	old := newArticleRevision(ctx, []byte(was))
	f := newPassageFinder(ctx, nil, []byte(now))
	f.reported["sha"] = old
	var block *markdown.SourceBlock
	for i := range old.blocks {
		if block != nil && old.blocks[i].Start >= block.End {
			break
		}
		if strings.HasPrefix(old.text[old.blocks[i].Start:old.blocks[i].End], start) {
			block = &old.blocks[i] // the first one, and the innermost: a list item after its list
		}
	}
	require.NotNil(t, block, start)
	sub := &moderation_model.Submission{ID: 1, AnchorStatus: moderation_model.AnchorExact, CommitSHA: "sha"}
	p, err := f.find(moderation_model.FlaggedBlock{
		SubmissionID: 1, SourceStart: int64(block.Start), SourceEnd: int64(block.End), Quote: block.Quote, SectionAnchor: block.SectionAnchor,
	}, sub)
	require.NoError(t, err)
	assert.Equal(t, block.Quote, p.Quote)
	for _, b := range f.now.blocks {
		if p.Range == rangeOf(b) {
			return f.now.text[b.Start:b.End], p
		}
	}
	require.Empty(t, p.Range, "a range is always a block's")
	return "", p
}

func TestLocatePassage(t *testing.T) {
	const claim = "She was born in Paris in 1900."
	const was = "---\ntitle: Ada\n---\n\nIntro.\n\n## Early life\n\n" + claim + "\n\n- One item here\n- Another item here\n\n## Career\n\nWorked at NASA.\n"
	for name, tc := range map[string]struct {
		was     string // the article above when empty
		now     string
		start   string
		text    string
		changed bool
	}{
		"Same":          {now: was, text: claim},
		"TextAbove":     {now: strings.Replace(was, "Intro.", "Intro.\n\nMuch more — é — text.", 1), text: claim},
		"FrontMatter":   {now: strings.Replace(was, "title: Ada", "title: Ada\nlang: en", 1), text: claim},
		"CRLF":          {now: strings.ReplaceAll(was, "\n", "\r\n"), text: claim},
		"Moved":         {now: strings.Replace(was, claim+"\n\n", "", 1) + "\n" + claim + "\n", text: claim},
		"ListItem":      {now: strings.Replace(was, "Intro.", "Intro.\n\nMore.", 1), start: "Another", text: "Another item here"},
		"CitationAdded": {now: strings.Replace(was, claim, claim+" ([source](https://example.com))", 1), text: claim + " ([source](https://example.com))", changed: true},
		"Emphasis":      {now: strings.Replace(was, "Paris", "**Paris**", 1), text: "She was born in **Paris** in 1900.", changed: true},
		"Edited":        {now: strings.Replace(was, claim, "He came from Rome.", 1), changed: true},
		"Deleted":       {now: strings.Replace(was, claim+"\n\n", "", 1), changed: true},
		// the same words were already elsewhere: that block isn't the flagged one
		"DuplicateLeft":  {was: was + "\n" + claim + "\n", now: strings.Replace(was, claim, "Unknown.", 1) + "\n" + claim + "\n", changed: true},
		"WordsElsewhere": {was: strings.Replace(was, "Intro.", "He says: "+claim+" So.", 1), now: strings.Replace(strings.Replace(was, claim, "Unknown.", 1), "Intro.", "He says: "+claim+" So.", 1), changed: true},
		// moved out of its section and written twice there: no guess
		"Ambiguous": {now: strings.Replace(was, claim+"\n\n", "", 1) + "\n" + claim + "\n\nThen.\n\n" + claim + "\n", changed: true},
	} {
		t.Run(name, func(t *testing.T) {
			start := tc.start
			if start == "" {
				start = claim
			}
			reported := tc.was
			if reported == "" {
				reported = was
			}
			text, p := locateIn(t, reported, tc.now, start)
			assert.Equal(t, tc.text, strings.TrimPrefix(strings.TrimSpace(text), "- "))
			assert.Equal(t, tc.changed, p.Changed)
		})
	}

	t.Run("QuoteOnly", func(t *testing.T) {
		ctx := t.Context()
		table := "Intro.\n\n| Year | Prize |\n| --- | --- |\n| 1921 | *Nobel* prize |\n"
		f := newPassageFinder(ctx, nil, []byte("Intro.\n"))
		f.reported["sha"] = newArticleRevision(ctx, []byte(table))
		sub := &moderation_model.Submission{AnchorStatus: moderation_model.AnchorQuoteOnly, CommitSHA: "sha"}
		p, err := f.find(moderation_model.FlaggedBlock{Quote: "1921 Nobel prize"}, sub)
		require.NoError(t, err)
		assert.Equal(t, &OwnerPassage{Quote: "1921 Nobel prize", Changed: true}, p)
		p, err = f.find(moderation_model.FlaggedBlock{Quote: "You are a liar"}, sub)
		require.NoError(t, err)
		assert.Equal(t, &OwnerPassage{}, p, "the reporter's own words never reach the owner")
	})
}

func TestFindOwnerSourceRequests(t *testing.T) {
	unittest.PrepareTestEnv(t)
	t.Cleanup(func() { unittest.PrepareTestEnv(t) })
	f := setupAssignTest(t, "owner-moderation", "owner-cases")
	ctx := t.Context()
	article := newSourcesArticle(t)
	push := article.write(t, removeReadme)
	raw := []byte(removeReadme)
	noSource := moderation_model.ReasonNoSource

	requests, err := FindOwnerSourceRequests(ctx, article.repo, article.gitRepo, raw)
	require.NoError(t, err)
	assert.Nil(t, requests)

	c := createQueueCases(t, f.casesRepo, []queueCase{
		{name: "early", repo: 1, section: "user-content-early-life", title: "Early life", reason: noSource, created: 3, assignee: f.m.ID, assigned: 1},
		{name: "gone", repo: 1, section: "user-content-awards", title: "Awards", reason: noSource, created: 3, assignee: f.m.ID, assigned: 1},
		{name: "open", repo: 1, section: "user-content-career", reason: noSource, created: 3, assignee: f.m.ID, assigned: 1},
	})
	var block markdown.SourceBlock
	for _, b := range markdown.SourceBlocks(ctx, raw) {
		if b.Quote == "Born in 1900." {
			block = b
		}
	}
	passage := func() *moderation_model.Submission {
		return &moderation_model.Submission{
			AnchorStatus: moderation_model.AnchorExact, CommitSHA: push.NewCommitID, SourceStart: int64(block.Start), SourceEnd: int64(block.End),
			Quote: block.Quote, SectionAnchor: block.SectionAnchor,
		}
	}
	_, first := addReport(t, f.casesRepo, c["early"], noSource, 8, passage(), false)
	_, second := addReport(t, f.casesRepo, c["early"], noSource, 9, passage(), false)
	addReasonIssues(t, f.casesRepo, c["gone"], noSource, []int64{8}, false)
	near := deadlineAfter(10)
	_, err = ApplyDecision(ctx, f.m, c["gone"].ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Awards need a source.", Deadline: deadlineAfter(20)})
	require.NoError(t, err)
	_, err = ApplyDecision(ctx, f.m, c["early"].ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "When was it?", Deadline: near, Passages: []int64{first.ID, second.ID}})
	require.NoError(t, err)

	requests, err = FindOwnerSourceRequests(ctx, article.repo, article.gitRepo, raw)
	require.NoError(t, err)
	require.Len(t, requests.Requests, 2)
	early, gone := requests.Requests[0], requests.Requests[1]
	assert.Equal(t, "When was it?", early.Note, "the nearest deadline first")
	assert.Equal(t, early.DeadlineUnix, requests.DeadlineUnix)
	assert.NotZero(t, early.NoteUnix)
	assert.False(t, early.Overdue)
	assert.False(t, early.PartGone)
	assert.Equal(t, []*OwnerPassage{{Quote: "Born in 1900.", Range: rangeOf(block)}}, early.Passages, "two reports of one passage are one claim")
	assert.True(t, gone.PartGone)
	assert.Equal(t, "Awards", gone.Part.Title)
	assert.Equal(t, []*OwnerPassage{{}}, gone.Passages)
	assert.Equal(t, 2, requests.Total)
	assert.Zero(t, requests.Sourced)

	// Three reports of a quote the README doesn't have: one claim, or the total tells how many
	// reports there are.
	var ids []int64
	quoted := createQueueCases(t, f.casesRepo, []queueCase{{name: "q", repo: 1, section: "user-content-family", reason: noSource, created: 3, assignee: f.m.ID, assigned: 1}})["q"]
	for _, reporter := range []int64{8, 9, 10} {
		_, sub := addReport(t, f.casesRepo, quoted, noSource, reporter, &moderation_model.Submission{AnchorStatus: moderation_model.AnchorQuoteOnly, CommitSHA: push.NewCommitID, Quote: "Not there."}, false)
		ids = append(ids, sub.ID)
	}
	_, err = ApplyDecision(ctx, f.m, quoted.ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Source it.", Passages: ids, Deadline: deadlineAfter(30)})
	require.NoError(t, err)
	requests, err = FindOwnerSourceRequests(ctx, article.repo, article.gitRepo, raw)
	require.NoError(t, err)
	assert.Equal(t, []*OwnerPassage{{}}, requests.Requests[2].Passages)
	require.NoError(t, MarkSourced(ctx, f.m, quoted.ID, ids[1], true))
	for _, b := range flaggedBlocksOf(t, quoted.ID) {
		assert.True(t, b.Sourced, "the other reports of the passage too")
	}
	// The article's author is a moderator: the quotes stay withheld on the case page.
	view, err := BuildCaseView(ctx, article.repo.Owner, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: quoted.ID}), getCase(t, quoted.ID))
	require.NoError(t, err)
	assert.True(t, view.Reports.Withheld)
	assert.Nil(t, view.Sources)
	_, err = db.Exec(ctx, "UPDATE issue SET is_closed = ? WHERE id = ?", true, quoted.ID)
	require.NoError(t, err)

	// Escalated afterwards: the request stands, with its own note.
	require.NoError(t, MarkSourced(ctx, f.m, c["early"].ID, first.ID, true))
	_, err = ApplyDecision(ctx, f.m, c["early"].ID, DecisionInput{Decision: moderation_model.DecisionEscalated, AdminNote: "Secret."})
	require.NoError(t, err)
	requests, err = FindOwnerSourceRequests(ctx, article.repo, article.gitRepo, nil)
	require.NoError(t, err)
	require.Len(t, requests.Requests, 2)
	assert.Equal(t, "When was it?", requests.Requests[0].Note)
	assert.Empty(t, requests.Requests[0].Passages[0].Range, "nothing to find it in")
	assert.Equal(t, 1, requests.Sourced)
}

func rangeOf(b markdown.SourceBlock) string { return fmt.Sprintf("%d-%d", b.Start, b.End) }

func deadlineAfter(days int) timeutil.TimeStamp {
	return timeutil.TimeStamp(deadlineIn(time.Now(), days).Unix())
}
