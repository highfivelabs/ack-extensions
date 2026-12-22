// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cfn

import (
	"encoding/json"
	"testing"
)

func TestFactsPreservesSchemaInstanceValues(t *testing.T) {
	data, err := Facts([]byte(`{"description":"prose","properties":{"Mode":{"description":"prose","enum":[{"title":"allowed"}],"default":{"description":"value"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Description string
		Properties  map[string]struct {
			Description string
			Enum        []map[string]string
			Default     map[string]string
		}
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	mode := got.Properties["Mode"]
	if got.Description != "" || mode.Description != "" || len(mode.Enum) != 1 ||
		mode.Enum[0]["title"] != "allowed" || mode.Default["description"] != "value" {
		t.Fatalf("incorrect facts-only schema: %s", data)
	}
}
