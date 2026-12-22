// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

const (
	schemaZipPath        = "docs/coverage/inputs/CloudformationSchema.zip"
	provenancePath       = "docs/coverage/cloudcontrol-provenance.json"
	cloudFormationSource = "https://schema.cloudformation.us-east-1.amazonaws.com/CloudformationSchema.zip"
)

type provenance struct {
	Generated string           `json:"generated"`
	Version   int              `json:"version"`
	Source    string           `json:"source"`
	Kinds     []kindProvenance `json:"kinds"`
}

type kindProvenance struct {
	Group    string `json:"group"`
	Kind     string `json:"kind"`
	TypeName string `json:"typeName"`
	SHA256   string `json:"sha256"`
}

func (k kindProvenance) name() string { return k.Group + "/" + k.Kind }

func schemaDigest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func writeProvenance(root string, kinds []generated, schemas map[string][]byte) error {
	m := provenance{Generated: header, Version: 1, Source: cloudFormationSource, Kinds: make([]kindProvenance, 0, len(kinds))}
	for _, kind := range kinds {
		raw, ok := schemas[kind.File]
		if !ok {
			return fmt.Errorf("%s: cannot record provenance without %s", kind.TypeName, kind.File)
		}
		m.Kinds = append(m.Kinds, kindProvenance{Group: kind.Group, Kind: kind.Kind, TypeName: kind.TypeName, SHA256: schemaDigest(raw)})
	}
	sort.Slice(m.Kinds, func(i, j int) bool { return m.Kinds[i].name() < m.Kinds[j].name() })
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(root, provenancePath), append(data, '\n'))
}

func reportSchemaDrift(root, headPath string, out io.Writer) error {
	raw, err := os.ReadFile(filepath.Join(root, provenancePath))
	if err != nil {
		return err
	}
	var m provenance
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("read Cloud Control provenance: %w", err)
	}
	if m.Version != 1 || m.Source != cloudFormationSource || len(m.Kinds) == 0 {
		return fmt.Errorf("Cloud Control provenance has an unsupported version or source, or no kinds")
	}
	pinned, err := readZip(filepath.Join(root, schemaZipPath))
	if err != nil {
		return err
	}
	head, err := readZip(headPath)
	if err != nil {
		return err
	}
	if len(head) == 0 {
		return fmt.Errorf("current CloudFormation archive has no JSON schemas")
	}

	var findings strings.Builder
	sort.Slice(m.Kinds, func(i, j int) bool { return m.Kinds[i].name() < m.Kinds[j].name() })
	behind := 0
	for i, kind := range m.Kinds {
		if kind.Group == "" || kind.Kind == "" || kind.TypeName == "" || (i > 0 && kind.name() == m.Kinds[i-1].name()) {
			return fmt.Errorf("invalid or duplicate kind in provenance: %s", kind.name())
		}
		file := schemaFile(kind.TypeName)
		old, ok := pinned[file]
		if !ok || schemaDigest(old) != kind.SHA256 {
			return fmt.Errorf("%s: baseline schema %s does not match recorded digest %s", kind.name(), file, kind.SHA256)
		}
		current, present := head[file]
		if present && schemaDigest(current) == kind.SHA256 {
			continue
		}

		if !present {
			behind++
			fmt.Fprintf(&findings, "\n### %s (%s)\n\nType removed from the source archive.\n", kind.name(), kind.TypeName)
			continue
		}
		before, _, err := schemaFacts(old, kind.TypeName)
		if err != nil {
			return fmt.Errorf("baseline schema %s: %w", file, err)
		}
		after, headDigest, err := schemaFacts(current, kind.TypeName)
		if err != nil {
			return fmt.Errorf("current schema %s: %w", file, err)
		}
		if reflect.DeepEqual(before, after) {
			continue
		}

		behind++
		fmt.Fprintf(&findings, "\n### %s (%s)\n\n", kind.name(), kind.TypeName)
		fmt.Fprintf(&findings, "Recorded SHA-256: `%s`. Current schema facts SHA-256: `%s`.\n\n", kind.SHA256, headDigest)
		writeSchemaChanges(&findings, "", before, after)
	}

	var report strings.Builder
	fmt.Fprintf(&report, "# Cloud Control schema drift\n\n%d of %d Cloud Control kinds differ from the current CloudFormation source.\n", behind, len(m.Kinds))
	report.WriteString(findings.String())
	_, err = io.WriteString(out, report.String())
	return err
}

// Apply the same facts-only filter that prepares the pinned coverage zip.
func schemaFacts(raw []byte, typeName string) (map[string]any, string, error) {
	if !json.Valid(raw) {
		return nil, "", fmt.Errorf("invalid JSON")
	}
	facts, err := cfn.Facts(raw)
	if err != nil {
		return nil, "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(facts))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, "", err
	}
	if object["typeName"] != typeName {
		return nil, "", fmt.Errorf("expected typeName %q", typeName)
	}
	return object, schemaDigest(facts), nil
}

func writeSchemaChanges(out *strings.Builder, path string, before, after map[string]any) {
	keys := make(map[string]struct{}, len(before)+len(after))
	for key := range before {
		keys[key] = struct{}{}
	}
	for key := range after {
		keys[key] = struct{}{}
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		pointer := path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
		old, had := before[key]
		current, has := after[key]
		switch {
		case !had:
			fmt.Fprintf(out, "- Added %s%s\n", inlineJSON(pointer), schemaValue(current))
		case !has:
			fmt.Fprintf(out, "- Removed %s%s\n", inlineJSON(pointer), schemaValue(old))
		case reflect.DeepEqual(old, current):
		default:
			oldObject, oldIsObject := old.(map[string]any)
			newObject, newIsObject := current.(map[string]any)
			if oldIsObject && newIsObject {
				writeSchemaChanges(out, pointer, oldObject, newObject)
			} else {
				fmt.Fprintf(out, "- Changed %s", inlineJSON(pointer))
				if from, to := schemaValue(old), schemaValue(current); from != "" && to != "" {
					fmt.Fprintf(out, " from %s to %s", strings.TrimSpace(from), strings.TrimSpace(to))
				}
				out.WriteByte('\n')
			}
		}
	}
}

// Keep schema descriptions and large objects out of the report. Short
// values show changes such as a field's type or a new read-only pointer.
func schemaValue(value any) string {
	if _, isObject := value.(map[string]any); isObject {
		return ""
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > 160 {
		return ""
	}
	return " " + codeSpan(data)
}

func inlineJSON(value string) string {
	data, _ := json.Marshal(value)
	return codeSpan(data[1 : len(data)-1])
}

func codeSpan(data []byte) string {
	return "`" + strings.ReplaceAll(string(data), "`", "\\u0060") + "`"
}
