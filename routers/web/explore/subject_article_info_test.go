// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package explore

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCountCitedSources(t *testing.T) {
	assert.Equal(t, 0, countCitedSources("# Title\n\nNo sources."))
	assert.Equal(t, 2, countCitedSources("A.[^1] B.[^2] A again.[^1] Unknown.[^9]\n\n[^1]: One.\n[^2]: Two.\n[^3]: Never cited.\n"))
	// fenced code is not the article's text
	assert.Equal(t, 1, countCitedSources("A.[^a]\n\n```\nB.[^b]\n[^b]: in code\n```\n\n[^a]: One.\n"))
	// nor inline code or an escaped reference (CI review #12); a backslash escaped itself, written
	// \\[^1] in the Markdown, leaves a reference
	assert.Equal(t, 0, countCitedSources("Literal `[^1]`.\n\n[^1]: One.\n"))
	assert.Equal(t, 0, countCitedSources("Literal \\[^1].\n\n[^1]: One.\n"))
	assert.Equal(t, 1, countCitedSources("Cited \\\\[^1].\n\n[^1]: One.\n"))
	// a fence closes only with its own kind: "~~~" inside "```" is code
	assert.Equal(t, 1, countCitedSources("A.[^a]\n\n```\n~~~\nB.[^b]\n~~~\n```\n\n[^a]: One.\n[^b]: Two.\n"))
}

func TestExtractHeadings(t *testing.T) {
	got := extractHeadings(`<h1 id="user-content-apollo-11">Apollo 11</h1><p>x</p><h2 id="user-content-crew"><a class="anchor" href="#crew"></a>Crew</h2><h3 id="user-content-first-steps">First <em>steps</em><sup class="footnote-ref"><a href="#fn:1">[1]</a></sup></h3><h2>No id</h2>`)
	assert.Equal(t, []articleHeading{
		{Level: 1, Text: "Apollo 11", Anchor: "apollo-11"},
		{Level: 2, Text: "Crew", Anchor: "crew"},
		{Level: 3, Text: "First steps", Anchor: "first-steps"},
	}, got)
}
