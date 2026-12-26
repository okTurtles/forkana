// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"regexp"
	"sort"
	"strings"

	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/container"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/util"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// CaseLine is one line of an article's README, numbered as in the README itself (from 1),
// after end-of-line normalisation: the space the report offsets count in.
type CaseLine struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
	// Heading is set on the line a Markdown heading starts on, as the parser reads it (not a
	// "#" inside a code block or a "#hashtag"), with the heading's text: the case page shows it
	// in bold without its marks (#543). Set by markHeadings; lineDiff carries it to DiffLine.
	Heading     bool   `json:"heading,omitempty"`
	HeadingText string `json:"heading_text,omitempty"`
	// InHeading is set on a heading's other lines: a setext heading's further text lines and
	// its "===" or "---" underline. HeadingText already has their text: the page skips them.
	InHeading bool `json:"in_heading,omitempty"`
}

// articleLines is a README split into lines, with what the case page needs to find a part of
// it: the blocks of its parse, and the line its body starts on (after the front matter).
type articleLines struct {
	lines     []string
	blocks    []markdown.SourceBlock
	bodyStart int // the first line after the front matter, from 1
	lineStart []int
}

// newArticleLines splits a README, normalised as the report offsets are, and parses its blocks.
func newArticleLines(ctx context.Context, raw []byte) *articleLines {
	full := util.NormalizeEOL(raw)
	text := strings.TrimSuffix(string(full), "\n")
	a := &articleLines{blocks: markdown.SourceBlocks(ctx, raw), bodyStart: 1}
	if len(full) > 0 {
		a.lines = strings.Split(text, "\n")
	}
	a.lineStart = make([]int, len(a.lines))
	offset := 0
	for i, l := range a.lines {
		a.lineStart[i] = offset
		offset += len(l) + 1
	}
	// a front matter that doesn't parse is left in the body, as the renderer leaves it
	if body, err := markdown.ExtractMetadataBytes(full, &markdown.RenderConfig{}); err == nil {
		a.bodyStart = a.lineOf(len(full) - len(body))
	}
	return a
}

// lineOf returns the number of the line holding the byte offset.
func (a *articleLines) lineOf(offset int) int {
	// the number of lines that start at or before the offset
	return max(sort.Search(len(a.lineStart), func(i int) bool { return a.lineStart[i] > offset }), 1)
}

// part returns the lines of a part of the README: a heading's id, the introduction or the whole
// article (the moderation_model.Section* values). A section runs from its heading to the next
// heading of the same level or a higher one, so its subsections are in it; the introduction
// runs from after the front matter to the first heading; the whole article is every line,
// front matter included, as the report offsets count. ok is false when the README has no such
// part (the heading was removed or renamed, or nothing comes before the first heading).
// Blank lines at either end of a section or the introduction are left out; the whole article
// is every line as it is.
func (a *articleLines) part(section string) (lines []CaseLine, ok bool) {
	first, last := 1, len(a.lines)
	switch section {
	case moderation_model.SectionWholeArticle:
		return a.slice(first, last), true
	case moderation_model.SectionIntro:
		hasIntro := false
		for _, b := range a.blocks {
			if b.Kind == "heading" {
				last = a.lineOf(b.Start) - 1
				break
			}
			hasIntro = true
		}
		if !hasIntro {
			return nil, false
		}
		first = a.bodyStart
	default:
		found := false
		for i, b := range a.blocks {
			if b.Kind != "heading" || b.SectionAnchor != section {
				continue
			}
			found, first = true, a.lineOf(b.Start)
			for _, next := range a.blocks[i+1:] {
				if next.Kind == "heading" && next.Level <= b.Level {
					last = a.lineOf(next.Start) - 1
					break
				}
			}
			break
		}
		if !found {
			return nil, false
		}
	}
	for first <= last && strings.TrimSpace(a.lines[first-1]) == "" {
		first++
	}
	for last >= first && strings.TrimSpace(a.lines[last-1]) == "" {
		last--
	}
	return a.slice(first, last), true
}

// without returns the README without its lines first to last (numbered from 1), with a final
// newline. A blank line left on both sides of the cut becomes one, and lines joined by the cut
// get one between them, so the text on either side parses as before (a setext heading or a
// lazy continuation would take the line above it).
func (a *articleLines) without(first, last int) string {
	kept := make([]string, 0, len(a.lines)+1)
	kept = append(kept, a.lines[:first-1]...)
	rest := a.lines[last:]
	if len(kept) > 0 && len(rest) > 0 {
		keptBlank := strings.TrimSpace(kept[len(kept)-1]) == ""
		restBlank := strings.TrimSpace(rest[0]) == ""
		switch {
		case keptBlank && restBlank:
			rest = rest[1:]
		case !keptBlank && !restBlank:
			kept = append(kept, "")
		}
	}
	kept = append(kept, rest...)
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "\n") + "\n"
}

// setextUnderline is the line under a setext heading's text.
var setextUnderline = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)

// markHeadings marks the lines that start a heading block, with the heading's text, and the
// heading's other lines (a setext heading's: the parser's block ends before its underline).
func (a *articleLines) markHeadings(lines []CaseLine) []CaseLine {
	headings := map[int]string{}
	rest := container.Set[int]{}
	for _, b := range a.blocks {
		if b.Kind != "heading" {
			continue
		}
		first, last := a.lineOf(b.Start), a.lineOf(max(b.End-1, b.Start))
		headings[first] = b.Quote
		for n := first + 1; n <= last; n++ {
			rest.Add(n)
		}
		atx := strings.HasPrefix(strings.TrimLeft(a.lines[first-1], " "), "#")
		if !atx && last < len(a.lines) && setextUnderline.MatchString(a.lines[last]) {
			rest.Add(last + 1)
		}
	}
	for i, l := range lines {
		if text, ok := headings[l.Number]; ok {
			lines[i].Heading, lines[i].HeadingText = true, text
		} else if rest.Contains(l.Number) {
			lines[i].InHeading = true
		}
	}
	return lines
}

// slice returns the lines first to last, numbered.
func (a *articleLines) slice(first, last int) []CaseLine {
	if first > last {
		return []CaseLine{}
	}
	out := make([]CaseLine, 0, last-first+1)
	for n := first; n <= last; n++ {
		out = append(out, CaseLine{Number: n, Text: a.lines[n-1]})
	}
	return out
}

// The kinds of DiffLine.
const (
	DiffEqual  = " "
	DiffDelete = "-"
	DiffInsert = "+"
)

// DiffLine is one line of a change. Old and New are its numbers in the README before and after;
// 0 on the side it isn't on.
type DiffLine struct {
	Op   string `json:"op"`
	Old  int    `json:"old"`
	New  int    `json:"new"`
	Text string `json:"text"`
	// Heading is set on the line a Markdown heading starts on (as CaseLine.Heading): in the
	// README before for a removed line, in the README after for an added or unchanged one.
	Heading bool `json:"heading,omitempty"`
	// HeadingText is the text to show for a heading. It is empty when the page must show Text
	// instead: the heading's text would hide part of a change (a link's address, formatting).
	// A change of only a heading's marks (its level) isn't covered: both sides show the same text.
	HeadingText string `json:"heading_text,omitempty"`
	// InHeading is set on a heading's other lines (as CaseLine.InHeading) that the page leaves
	// out, because the HeadingText above them has their text. It is never set on a changed line
	// unless its heading line changed with it, so it is never left out on its own.
	InHeading bool `json:"in_heading,omitempty"`
}

// DiffHunk is one change with the unchanged lines around it: "Change 1 of 3" is a hunk.
// OldStart and NewStart are the hunk's first line on each side, 0 when it has none there.
type DiffHunk struct {
	OldStart int        `json:"old_start"`
	OldLines int        `json:"old_lines"`
	NewStart int        `json:"new_start"`
	NewLines int        `json:"new_lines"`
	Lines    []DiffLine `json:"lines"`
}

// diffHeading is the last heading lineDiff met on one side: its first line's op, and whether
// its HeadingText was sent, so that its other lines needn't show.
type diffHeading struct {
	op       string
	textSent bool
}

// markChanged sets the heading fields of a removed or added line from its README line. last is
// the last heading on the line's side; it returns the one for the next line.
func (l *DiffLine) markChanged(line CaseLine, last diffHeading) diffHeading {
	if line.Heading {
		l.Heading = true
		if onlyMarksLost(line.Text, line.HeadingText) {
			l.HeadingText = line.HeadingText
		}
		return diffHeading{op: l.Op, textSent: l.HeadingText != ""}
	}
	l.InHeading = line.InHeading && last.textSent && last.op == l.Op
	return last
}

// onlyMarksLost reports whether showing a heading's text in place of its line loses nothing but
// the "#" marks and the spaces around them.
func onlyMarksLost(line, headingText string) bool {
	left, right, found := strings.Cut(line, headingText)
	return headingText != "" && found && strings.Trim(left+right, "# \t") == ""
}

// diffContext is how many unchanged lines a hunk keeps on each side of its changes.
const diffContext = 3

// lineDiff compares two runs of README lines, line by line, and returns the changes in hunks
// with context unchanged lines around each. Changes at most twice the context apart share a
// hunk. No hunks means no change. Only the lines' text is compared; their heading marks, when
// markHeadings has set them, are carried to the DiffLines.
func lineDiff(before, after []CaseLine, context int) []DiffHunk {
	return hunks(alignLines(before, after), context)
}

// alignLines compares two runs of README lines, line by line, and returns every line of both:
// the unchanged ones once, with their numbers on each side.
func alignLines(before, after []CaseLine) []DiffLine {
	join := func(lines []CaseLine) string {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString(l.Text)
			b.WriteByte('\n')
		}
		return b.String()
	}
	dmp := diffmatchpatch.New()
	// line mode: each line becomes one rune, so the diff never splits a line
	a, b, lineArray := dmp.DiffLinesToChars(join(before), join(after))
	diffs := dmp.DiffCharsToLines(dmp.DiffMain(a, b, false), lineArray)

	all := make([]DiffLine, 0, max(len(before), len(after)))
	var oldHeading, newHeading diffHeading // the last heading on each side
	oi, ni := 0, 0
	for _, d := range diffs {
		for _, text := range strings.SplitAfter(d.Text, "\n") {
			if text == "" {
				continue // after the last line's newline
			}
			text = strings.TrimSuffix(text, "\n")
			switch d.Type {
			case diffmatchpatch.DiffEqual:
				l := DiffLine{Op: DiffEqual, Old: before[oi].Number, New: after[ni].Number, Text: text, Heading: after[ni].Heading}
				// one line faces both versions: with two different heading texts (another line
				// of a setext heading changed), neither is right for both
				if l.Heading && (!before[oi].Heading || before[oi].HeadingText == after[ni].HeadingText) {
					l.HeadingText = after[ni].HeadingText
				}
				l.InHeading = after[ni].InHeading && newHeading.textSent
				if before[oi].Heading {
					oldHeading = diffHeading{op: DiffEqual, textSent: l.HeadingText != ""}
				}
				if l.Heading {
					newHeading = diffHeading{op: DiffEqual, textSent: l.HeadingText != ""}
				}
				all = append(all, l)
				oi++
				ni++
			case diffmatchpatch.DiffDelete:
				l := DiffLine{Op: DiffDelete, Old: before[oi].Number, Text: text}
				oldHeading = l.markChanged(before[oi], oldHeading)
				all = append(all, l)
				oi++
			case diffmatchpatch.DiffInsert:
				l := DiffLine{Op: DiffInsert, New: after[ni].Number, Text: text}
				newHeading = l.markChanged(after[ni], newHeading)
				all = append(all, l)
				ni++
			}
		}
	}
	return all
}

// hunks groups the changed lines with their context.
func hunks(all []DiffLine, context int) []DiffHunk {
	var out []DiffHunk
	for i := 0; i < len(all); {
		if all[i].Op == DiffEqual {
			i++
			continue
		}
		start := max(i-context, 0)
		end := i // one past the last changed line of the hunk
		for j := i; j < len(all); j++ {
			if all[j].Op != DiffEqual {
				end = j + 1
			} else if j-end >= 2*context {
				break
			}
		}
		stop := min(end+context, len(all))
		h := DiffHunk{Lines: append([]DiffLine(nil), all[start:stop]...)}
		for _, l := range h.Lines {
			if l.Old > 0 {
				if h.OldStart == 0 {
					h.OldStart = l.Old
				}
				h.OldLines++
			}
			if l.New > 0 {
				if h.NewStart == 0 {
					h.NewStart = l.New
				}
				h.NewLines++
			}
		}
		out = append(out, h)
		i = stop
	}
	return out
}
