// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"fmt"
	"math"
	"testing"

	moderation_service "code.gitea.io/gitea/services/moderation"

	"github.com/stretchr/testify/assert"
)

func TestParseTakeCount(t *testing.T) {
	for in, tc := range map[string]struct {
		n  int
		ok bool
	}{
		"":                      {1, true},
		"1":                     {1, true},
		"7":                     {7, true},
		"0":                     {0, false},
		"-3":                    {0, false},
		"abc":                   {0, false},
		"2.5":                   {0, false},
		"99999999999999999999":  {math.MaxInt, true}, // clamped by the service
		"-99999999999999999999": {0, false},
	} {
		t.Run(in, func(t *testing.T) {
			n, ok := parseTakeCount(in)
			assert.Equal(t, tc.ok, ok)
			if tc.ok {
				assert.Equal(t, tc.n, n)
			}
		})
	}
}

func TestRefusalCode(t *testing.T) {
	for err, want := range map[error]string{
		moderation_service.ErrAtLimit:                            codeAtLimit,
		moderation_service.ErrNoneLeft:                           codeNoneLeft,
		moderation_service.ErrAlreadyAssigned:                    codeAlreadyAssigned,
		moderation_service.ErrEscalated:                          codeEscalated,
		moderation_service.ErrOwnCase:                            codeOwnCase,
		moderation_service.ErrCaseClosed:                         codeClosed,
		moderation_service.ErrNotYours:                           codeNotYours,
		fmt.Errorf("wrapped: %w", moderation_service.ErrAtLimit): codeAtLimit,
		errors.New("anything else"):                              "",
	} {
		assert.Equal(t, want, refusalCode(err), err.Error())
	}
}
