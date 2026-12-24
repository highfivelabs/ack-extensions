// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

func TestCommittedProvenanceMatchesGeneratedKinds(t *testing.T) {
	root := filepath.Join("..", "..")
	_, schemas, err := readConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []generated
	for _, kind := range registry.Types {
		kinds = append(kinds, generated{
			Group: kind.Group, Kind: kind.Kind, TypeName: kind.TypeName, File: schemaFile(kind.TypeName),
		})
	}
	got, err := os.ReadFile(filepath.Join(root, provenancePath))
	if err != nil {
		t.Fatal(err)
	}
	wantDir := t.TempDir()
	if err := writeProvenance(wantDir, kinds, schemas); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(wantDir, provenancePath))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("committed provenance differs from the generated kinds or their pinned schemas")
	}
}

func TestReportSchemaDrift(t *testing.T) {
	const before = `{"typeName":"AWS::Test::Widget","properties":{"Size":{"type":"integer"},"Old":{},"Nest":{"properties":{"a/b~c":{"type":"string"}}}},"required":["Old"]}`
	const after = `{"typeName":"AWS::Test::Widget","properties":{"Size":{"type":"string"},"New":{},"Nest":{"properties":{"a/b~c":{"type":"number"}}}},"required":["New"]}`
	const unchanged = `{"typeName":"AWS::Test::Unchanged"}`
	const withProse = `{ "description": "Upstream documentation", "typeName": "AWS::Test::Unchanged" }`
	const removed = `{"typeName":"AWS::Test::Removed"}`
	pinned := map[string]string{
		"aws-test-widget.json": before, "aws-test-unchanged.json": unchanged, "aws-test-removed.json": removed,
	}
	root := t.TempDir()
	archive(t, filepath.Join(root, schemaZipPath), pinned, zip.Store)
	entries := []generated{
		{Group: "test.example", Kind: "WidgetAlias", TypeName: "AWS::Test::Widget", File: "aws-test-widget.json"},
		{Group: "test.example", Kind: "Unchanged", TypeName: "AWS::Test::Unchanged", File: "aws-test-unchanged.json"},
		{Group: "test.example", Kind: "Removed", TypeName: "AWS::Test::Removed", File: "aws-test-removed.json"},
	}
	schemas, err := readZip(filepath.Join(root, schemaZipPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeProvenance(root, entries, schemas); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(root, "head.zip")
	archive(t, head, pinned, zip.Deflate)
	var report bytes.Buffer
	if err := reportSchemaDrift(root, head, &report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.String(), "0 of 3") {
		t.Fatalf("repacked archive reported drift:\n%s", &report)
	}

	archive(t, head, map[string]string{"aws-test-widget.json": after, "aws-test-unchanged.json": withProse}, zip.Deflate)
	report.Reset()
	if err := reportSchemaDrift(root, head, &report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"2 of 3", "test.example/WidgetAlias", "AWS::Test::Removed", "removed from the source",
		"/properties/Nest/properties/a~1b~0c/type", "/properties/Size/type", "/properties/Old",
		"/properties/New", "/required", "from `\"integer\"` to `\"string\"`",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report missing %q:\n%s", want, &report)
		}
	}
	if strings.Contains(report.String(), "Unchanged") {
		t.Errorf("report includes unchanged kind:\n%s", &report)
	}

	archive(t, head, map[string]string{"aws-test-widget.json": "invalid"}, zip.Deflate)
	report.Reset()
	if err := reportSchemaDrift(root, head, &report); err == nil || report.Len() != 0 {
		t.Fatalf("invalid head gave err=%v and report %q", err, &report)
	}

	pinned["aws-test-widget.json"] = after
	archive(t, filepath.Join(root, schemaZipPath), pinned, zip.Store)
	if err := reportSchemaDrift(root, head, &report); err == nil || !strings.Contains(err.Error(), "digest") || report.Len() != 0 {
		t.Fatalf("mismatched baseline gave err=%v and report %q", err, &report)
	}
}

func archive(t *testing.T, path string, entries map[string]string, method uint16) {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, schema := range entries {
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(schema)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(path, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
}
