// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"strings"
	"testing"

	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/markup/markdown"

	"github.com/stretchr/testify/assert"
)

func TestArticleParts(t *testing.T) {
	intro := ArticlePart{ID: moderation_model.SectionIntro, Kind: PartIntro}
	whole := ArticlePart{ID: moderation_model.SectionWholeArticle, Kind: PartWhole}
	section := func(id, title string) ArticlePart {
		return ArticlePart{ID: "user-content-" + id, Kind: PartSection, Title: title}
	}
	long := strings.Repeat("long ", 60) // a 300-character heading id

	for name, tc := range map[string]struct {
		readme string
		want   []ArticlePart
	}{
		"NoHeadings":       {"Only text.\n\nMore text.\n", []ArticlePart{intro, whole}},
		"HeadingFirst":     {"# Title\n\nText.\n", []ArticlePart{section("title", "Title"), whole}},
		"TextThenHeadings": {"Intro.\n\n## Early life\n\nText.\n\n## Career\n\nMore.\n", []ArticlePart{intro, section("early-life", "Early life"), section("career", "Career"), whole}},
		"LongHeadingLeftOut": {
			"# " + long + "\n\nText.\n\n## Career\n\nMore.\n",
			[]ArticlePart{section("career", "Career"), whole},
		},
		"FrontMatterIsNotAnIntro": {"---\ntitle: Article\n---\n# Title\n\nText.\n", []ArticlePart{section("title", "Title"), whole}},
		"Empty":                   {"", []ArticlePart{whole}},
		// {#:intro} would give a heading the introduction's id
		"IntroIDLeftOut": {"Intro.\n\n## Evil {#:intro}\n\nText.\n\n## Career\n\nMore.\n", []ArticlePart{intro, section("career", "Career"), whole}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, ArticleParts(markdown.SourceBlocks(t.Context(), []byte(tc.readme))))
		})
	}
}
