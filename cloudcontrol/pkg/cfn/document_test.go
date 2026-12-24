// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cfn

import "testing"

func TestSatisfiesDocumentForms(t *testing.T) {
	s := &Schema{}
	text := `{"Version": "2012-10-17", "Statement": []}`
	object := map[string]any{"Statement": []any{}, "Version": "2012-10-17"}
	for _, c := range [][2]any{{text, object}, {object, text}} {
		if !s.Satisfies(&Prop{}, c[0], c[1]) {
			t.Errorf("%v does not satisfy %v", c[0], c[1])
		}
	}
	if s.Satisfies(&Prop{}, `{"Version": "2008-10-17"}`, object) || s.Satisfies(&Prop{}, "not json", object) {
		t.Error("a different document satisfies")
	}
}
