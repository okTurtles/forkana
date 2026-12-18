// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package v1_25_custom

import (
	"testing"

	"code.gitea.io/gitea/models/migrations/base"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test_AddTombstoneReasonToRepository tests the v337 migration: the column, and the existing
// tombstones marked as their author's.
func Test_AddTombstoneReasonToRepository(t *testing.T) {
	type Repository struct {
		ID           int64 `xorm:"pk autoincr"`
		LowerName    string
		IsTombstoned bool `xorm:"INDEX NOT NULL DEFAULT false"`
	}

	x, deferable := base.PrepareTestEnv(t, 0, new(Repository))
	defer deferable()
	if x == nil || t.Failed() {
		return
	}

	_, err := x.Insert(&Repository{LowerName: "live"}, &Repository{LowerName: "deleted", IsTombstoned: true})
	require.NoError(t, err)

	require.NoError(t, AddTombstoneReasonToRepository(x))

	reasonOf := func(name string) string {
		t.Helper()
		var reason string
		has, err := x.SQL("SELECT tombstone_reason FROM repository WHERE lower_name = ?", name).Get(&reason)
		require.NoError(t, err)
		require.True(t, has)
		return reason
	}
	assert.Empty(t, reasonOf("live"))
	assert.Equal(t, "author", reasonOf("deleted"))

	// running it again changes nothing
	_, err = x.Exec("UPDATE repository SET tombstone_reason = ? WHERE lower_name = ?", "moderation", "deleted")
	require.NoError(t, err)
	require.NoError(t, AddTombstoneReasonToRepository(x))
	assert.Equal(t, "moderation", reasonOf("deleted"))
}
