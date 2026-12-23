// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/excluded"
)

func TestGapNote(t *testing.T) {
	m := &model{gaps: excluded.Reasons{
		NoKind: map[string]string{"AWS::A::Gone": "shut; gone"},
		NotYet: map[string]string{"AWS::A::Later": "waits"},
	}}
	for typ, want := range map[string]string{"AWS::A::Gone": "no kind: shut, gone", "AWS::A::Later": "not yet: waits", "AWS::A::Open": ""} {
		if got := m.gapNote(typ); got != want {
			t.Errorf("gapNote(%s) = %q, want %q", typ, got, want)
		}
	}
}
