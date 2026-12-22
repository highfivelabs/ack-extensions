// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cfn

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// Facts is a registry schema without its description and title text. No file
// here carries AWS's own words (HFL-1167): names, types, formats, enums,
// defaults and constraints stay. A property named Description is an object,
// and stays.
func Facts(raw []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	dropProse(v)
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func dropProse(v any) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range []string{"description", "title", "$comment"} {
			if _, ok := x[k].(string); ok {
				delete(x, k)
			}
		}
		for _, key := range []string{"properties", "patternProperties", "definitions", "$defs", "dependencies", "dependentSchemas"} {
			children, _ := x[key].(map[string]any)
			for _, child := range children {
				dropProse(child)
			}
		}
		handlers, _ := x["handlers"].(map[string]any)
		for _, value := range handlers {
			handler, _ := value.(map[string]any)
			dropProse(handler["handlerSchema"])
		}
		for _, key := range []string{
			"typeConfiguration", "items", "additionalItems", "additionalProperties", "prefixItems",
			"unevaluatedItems", "unevaluatedProperties", "contains", "propertyNames",
			"oneOf", "anyOf", "allOf", "not", "if", "then", "else", "contentSchema",
		} {
			dropProse(x[key])
		}
	case []any:
		for _, c := range x {
			dropProse(c)
		}
	}
}

// FactsZip is the registry's schema zip with Facts applied to every schema,
// the same bytes for the same input.
func FactsZip(in []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(in), int64(len(in)))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(rc)
		if cerr := rc.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(f.Name, ".json") {
			if b, err = Facts(b); err != nil {
				return nil, err
			}
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
