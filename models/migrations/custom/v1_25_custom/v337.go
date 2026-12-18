// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package v1_25_custom

import (
	"xorm.io/xorm"
)

// AddTombstoneReasonToRepository adds tombstone_reason to the repository table: who turned the
// article into a tombstone, its author ("author") or a moderation decision ("moderation"), so
// the notice says which and only a moderation tombstone can be lifted. Every tombstone so far
// was its author's.
func AddTombstoneReasonToRepository(x *xorm.Engine) error {
	type Repository struct {
		TombstoneReason string `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	}
	if err := x.Sync(new(Repository)); err != nil {
		return err
	}
	// Idempotent: only the tombstones without a reason.
	_, err := x.Exec("UPDATE repository SET tombstone_reason = ? WHERE is_tombstoned = ? AND tombstone_reason = ?", "author", true, "")
	return err
}
