// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cfn

import (
	"strings"
	"testing"
)

func TestFacts(t *testing.T) {
	got, err := Facts([]byte(`{"typeName":"AWS::A::B","description":"Their words","properties":{"Description":{"type":"string","description":"Their words","title":"Theirs","maximum":9007199254740993}}}`))
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if strings.Contains(s, "Their") {
		t.Fatalf("text left: %s", s)
	}
	for _, want := range []string{`"Description": {`, `"type": "string"`, `9007199254740993`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
}
