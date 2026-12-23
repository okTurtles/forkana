// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"fmt"
	"strings"
	"testing"

	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/markup/markdown"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sectionArticle = "---\ntitle: Moon\n---\nIntro line.\n\n## Early life\n\nBorn.\n\n### School\n\nWent.\n\n## Career\n\nWorked.\n"

func partOf(t *testing.T, raw, section string) ([]CaseLine, bool) {
	t.Helper()
	a := newArticleLines(t.Context(), []byte(raw))
	return a.part(section)
}

func texts(lines []CaseLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return out
}

// TestMarkHeadings: only the parser's headings are marked, with their text (#543); a "#1" or
// "#hashtag" paragraph and a "#" comment in a code block keep their whole text. A setext
// heading's other lines, its underline included, are marked as part of it; a "---" rule after
// an ATX heading isn't.
func TestMarkHeadings(t *testing.T) {
	raw := "## Career\n\n#1 single in 1969\n\n#hashtag\n\n```\n# comment\n```\n\n### C# and more ##\n\nLater\nlife\n=====\n\n## Rule\n---\n"
	a := newArticleLines(t.Context(), []byte(raw))
	lines, ok := a.part(moderation_model.SectionWholeArticle)
	require.True(t, ok)
	var headings, rest []string
	for _, l := range a.markHeadings(lines) {
		if l.Heading {
			headings = append(headings, fmt.Sprintf("%d:%s", l.Number, l.HeadingText))
		}
		if l.InHeading {
			rest = append(rest, fmt.Sprintf("%d:%s", l.Number, l.Text))
		}
	}
	assert.Equal(t, []string{"1:Career", "11:C# and more", "13:Later life", "17:Rule"}, headings)
	assert.Equal(t, []string{"14:life", "15:====="}, rest)
}

func TestArticlePart(t *testing.T) {
	blocks := markdown.SourceBlocks(t.Context(), []byte(sectionArticle))
	id := func(title string) string {
		for _, b := range blocks {
			if b.Kind == "heading" && strings.HasSuffix(b.Quote, title) {
				return b.SectionAnchor
			}
		}
		t.Fatalf("no heading %q", title)
		return ""
	}

	t.Run("SectionWithSubsection", func(t *testing.T) {
		lines, ok := partOf(t, sectionArticle, id("Early life"))
		require.True(t, ok)
		assert.Equal(t, []string{"## Early life", "", "Born.", "", "### School", "", "Went."}, texts(lines))
		assert.Equal(t, 6, lines[0].Number, "the README's own line numbers, front matter included")
	})

	t.Run("Subsection", func(t *testing.T) {
		lines, ok := partOf(t, sectionArticle, id("School"))
		require.True(t, ok)
		assert.Equal(t, []string{"### School", "", "Went."}, texts(lines), "ends at the next heading of a higher level")
	})

	t.Run("LastSection", func(t *testing.T) {
		lines, ok := partOf(t, sectionArticle, id("Career"))
		require.True(t, ok)
		assert.Equal(t, []string{"## Career", "", "Worked."}, texts(lines))
	})

	t.Run("Intro", func(t *testing.T) {
		lines, ok := partOf(t, sectionArticle, moderation_model.SectionIntro)
		require.True(t, ok)
		assert.Equal(t, []string{"Intro line."}, texts(lines), "after the front matter")
		assert.Equal(t, 4, lines[0].Number)

		_, ok = partOf(t, "## Only\n\nText.\n", moderation_model.SectionIntro)
		assert.False(t, ok, "nothing before the first heading")
	})

	t.Run("Whole", func(t *testing.T) {
		lines, ok := partOf(t, sectionArticle, moderation_model.SectionWholeArticle)
		require.True(t, ok)
		assert.Len(t, lines, strings.Count(sectionArticle, "\n"))
		assert.Equal(t, "---", lines[0].Text)
	})

	t.Run("Gone", func(t *testing.T) {
		_, ok := partOf(t, sectionArticle, "user-content-no-such-heading")
		assert.False(t, ok)
	})

	t.Run("CRLF", func(t *testing.T) {
		lf, _ := partOf(t, sectionArticle, id("Career"))
		crlf, ok := partOf(t, strings.ReplaceAll(sectionArticle, "\n", "\r\n"), id("Career"))
		require.True(t, ok)
		assert.Equal(t, lf, crlf)
	})
}

func numbered(first int, lines ...string) []CaseLine {
	out := make([]CaseLine, len(lines))
	for i, l := range lines {
		out[i] = CaseLine{Number: first + i, Text: l}
	}
	return out
}

func TestArticleWithout(t *testing.T) {
	without := func(text string, first, last int) string {
		return newArticleLines(t.Context(), []byte(text)).without(first, last)
	}
	assert.Equal(t, "A\n\nC\n", without("A\n\n## B\nb\n\nC\n", 3, 4), "two blank lines become one")
	assert.Equal(t, "Text\n\nNext\n----\n", without("Text\n## B\nb\nNext\n----\n", 2, 3), "joined lines are kept apart")
	assert.Equal(t, "A\n", without("A\n\n## B\nb\n", 3, 4), "no trailing blank line")
}

func TestLineDiff(t *testing.T) {
	t.Run("Unchanged", func(t *testing.T) {
		lines := numbered(5, "a", "b")
		assert.Empty(t, lineDiff(lines, numbered(9, "a", "b"), diffContext))
	})

	t.Run("OneChange", func(t *testing.T) {
		before := numbered(10, "1", "2", "3", "4", "5", "6", "7", "8")
		after := numbered(20, "1", "2", "3", "4", "five", "6", "7", "8")
		h := lineDiff(before, after, 2)
		assert.Equal(t, []DiffHunk{{OldStart: 12, OldLines: 5, NewStart: 22, NewLines: 5, Lines: []DiffLine{
			{Op: DiffEqual, Old: 12, New: 22, Text: "3"},
			{Op: DiffEqual, Old: 13, New: 23, Text: "4"},
			{Op: DiffDelete, Old: 14, Text: "5"},
			{Op: DiffInsert, New: 24, Text: "five"},
			{Op: DiffEqual, Old: 15, New: 25, Text: "6"},
			{Op: DiffEqual, Old: 16, New: 26, Text: "7"},
		}}}, h)
	})

	t.Run("SeparateChanges", func(t *testing.T) {
		before := numbered(1, "a", "1", "2", "3", "4", "5", "6", "b")
		after := numbered(1, "A", "1", "2", "3", "4", "5", "6", "B")
		assert.Len(t, lineDiff(before, after, 1), 2, "far apart: two changes")
		assert.Len(t, lineDiff(before, after, 3), 1, "within twice the context: one change")
	})

	t.Run("AllRemoved", func(t *testing.T) {
		h := lineDiff(numbered(3, "x", "y"), nil, diffContext)
		require.Len(t, h, 1)
		assert.Equal(t, 3, h[0].OldStart)
		assert.Zero(t, h[0].NewStart)
		assert.Equal(t, 2, h[0].OldLines)
	})
}

// TestLineDiffHeadings: the diff's lines carry the parser's headings (#574), and a heading's
// text never hides a change of its link or formatting. A change of only its level is not shown.
func TestLineDiffHeadings(t *testing.T) {
	marked := func(raw string) []CaseLine {
		a := newArticleLines(t.Context(), []byte(raw))
		lines, _ := a.part(moderation_model.SectionWholeArticle)
		return a.markHeadings(lines)
	}
	// each line as op and source, then "=> text" for a heading's text, "=> source" for a
	// heading that shows its source, "(hidden)" for a line left out
	diff := func(before, after string) []string {
		var out []string
		for _, h := range lineDiff(marked(before), marked(after), diffContext) {
			for _, l := range h.Lines {
				s := l.Op + l.Text
				switch {
				case l.HeadingText != "":
					assert.True(t, l.Heading)
					s += " => " + l.HeadingText
				case l.Heading:
					s += " => source"
				case l.InHeading:
					s += " (hidden)"
				}
				out = append(out, s)
			}
		}
		return out
	}

	for _, tt := range []struct {
		name, before, after string
		want                []string
	}{
		{"Unchanged", "## C#\nOld.\n", "## C#\nNew.\n", []string{" ## C# => C#", "-Old.", "+New."}},
		{"UnchangedWithLink", "## [Moon](/m)\nOld.\n", "## [Moon](/m)\nNew.\n", []string{" ## [Moon](/m) => Moon", "-Old.", "+New."}},
		{"UnchangedAutoLink", "## See <https://example.com>\nOld.\n", "## See <https://example.com>\nNew.\n", []string{" ## See <https://example.com> => See https://example.com", "-Old.", "+New."}},
		{"Changed", "## C\n", "### C# ##\n", []string{"-## C => C", "+### C# ## => C#"}},
		{"LevelChanged", "## Career\n", "### Career\n", []string{"-## Career => Career", "+### Career => Career"}},
		{"CodeComment", "```\n# old\n```\n", "```\n# new\n```\n", []string{" ```", "-# old", "+# new", " ```"}},
		{"Removed", "Intro.\n\n## Career\n\nWorked.\n", "Intro.\n", []string{" Intro.", "-", "-## Career => Career", "-", "-Worked."}},
		{"LinkAdded", "## Moon\n", "## [Moon](https://example.com)\n", []string{"-## Moon => Moon", "+## [Moon](https://example.com) => source"}},
		{"SetextAdded", "Intro.\n", "Intro.\n\nMoon\n===\n", []string{" Intro.", "+", "+Moon => Moon", "+=== (hidden)"}},
		{"SetextLinkAdded", "Moon\n===\n", "[Moon](/m)\n---\n", []string{"-Moon => Moon", "-=== (hidden)", "+[Moon](/m) => source", "+---"}},
		{"UnderlineChanged", "Moon\n===\n", "Moon\n---\n", []string{" Moon => Moon", "-===", "+---"}},
		{"UnderlineKept", "Moon\n===\n", "Sun\n===\n", []string{"-Moon => Moon", "+Sun => Sun", " === (hidden)"}},
		{"MultiLineEdited", "Early\nlife\n===\n", "Early\nyears\n===\n", []string{" Early => source", "-life", "+years", " ==="}},
		{"MultiLineUnchanged", "Early\nlife\n===\nOld.\n", "Early\nlife\n===\nNew.\n", []string{" Early => Early life", " life (hidden)", " === (hidden)", "-Old.", "+New."}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, diff(tt.before, tt.after))
		})
	}
}
