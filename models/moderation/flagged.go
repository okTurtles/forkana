// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"code.gitea.io/gitea/modules/json"
)

// FlaggedBlock is a passage Request sources asked the owner to source (Case.FlaggedBlocks). A
// block flags a reported passage (SubmissionID, its range and quote), or, on a case with no
// passage report, the case's part itself (SubmissionID 0). Sourced is set by the
// moderator who accepts a source for it; it is never detected.
type FlaggedBlock struct {
	SubmissionID  int64  `json:"submission_id"`
	SourceStart   int64  `json:"source_start"`
	SourceEnd     int64  `json:"source_end"`
	Quote         string `json:"quote"`
	SectionAnchor string `json:"section_anchor"`
	Sourced       bool   `json:"sourced"`
}

// MarshalFlaggedBlocks encodes the blocks for Case.FlaggedBlocks.
func MarshalFlaggedBlocks(blocks []FlaggedBlock) (string, error) {
	if blocks == nil {
		blocks = []FlaggedBlock{}
	}
	b, err := json.Marshal(blocks)
	return string(b), err
}

// ParseFlaggedBlocks decodes Case.FlaggedBlocks. An empty column is no block.
func ParseFlaggedBlocks(s string) ([]FlaggedBlock, error) {
	if s == "" {
		return nil, nil
	}
	var blocks []FlaggedBlock
	if err := json.Unmarshal([]byte(s), &blocks); err != nil {
		return nil, err
	}
	return blocks, nil
}
