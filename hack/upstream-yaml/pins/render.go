// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package pins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The lines around UPSTREAM.md's patch table. Everything between them but
// the table's two header lines is rendered from upstream.yaml.
const (
	patchesBegin = "<!-- patches: begin"
	patchesEnd   = "<!-- patches: end -->"
)

// rendersPatches says whether upstream.yaml is the source of the patch
// table: it is once any patch says what it does.
func (f *File) rendersPatches() bool {
	for _, p := range f.Patches {
		if p.What != "" {
			return true
		}
	}
	return false
}

// RenderPatches returns md with the patch table's rows replaced by
// upstream.yaml's patches, in their order. The table's header stays.
func (f *File) RenderPatches(md []byte) ([]byte, error) {
	lines := strings.Split(string(md), "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch t := strings.TrimSpace(l); {
		case strings.HasPrefix(t, patchesBegin) && begin < 0:
			begin = i
		case t == patchesEnd && begin >= 0 && end < 0:
			end = i
		}
	}
	if begin < 0 || end < 0 || end-begin < 3 {
		return nil, fmt.Errorf("UPSTREAM.md needs the patch table between a %q line and a %q line", patchesBegin+" ... -->", patchesEnd)
	}
	out := append([]string{}, lines[:begin+3]...)
	for _, p := range f.Patches {
		if p.What == "" || strings.ContainsAny(p.What+p.Candidate, "\r\n") {
			return nil, fmt.Errorf("upstream.yaml: patch %s needs a one-line `what` and `upstream_candidate`", filepath.Base(p.File))
		}
		// Controllers reuse patch names, so a row outside code-generator
		// says whose it is.
		name := "`" + filepath.Base(p.File) + "`"
		if dir := filepath.Base(filepath.Dir(p.File)); dir != "code-generator" && dir != "." {
			name += " (" + dir + ")"
		}
		out = append(out, fmt.Sprintf("| %s | %s | %s |", name, p.What, p.Candidate))
	}
	return []byte(strings.Join(append(out, lines[end:]...), "\n")), nil
}

// Render rewrites root/UPSTREAM.md's patch table from root/upstream.yaml.
func Render(root string) error {
	f, err := Load(filepath.Join(root, "upstream.yaml"))
	if err != nil {
		return err
	}
	path := filepath.Join(root, "UPSTREAM.md")
	md, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := f.RenderPatches(md)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

// AddPatch lists a patch file in root/upstream.yaml, in file-name order,
// and renders UPSTREAM.md. The rest of upstream.yaml is left as it is.
func AddPatch(root string, add Patch) error {
	if add.File == "" || add.Pin == "" || add.What == "" || add.Candidate == "" {
		return errors.New("a patch needs a file, a pin, what it does and whether it can go upstream")
	}
	if _, err := os.Stat(filepath.Join(root, add.File)); err != nil {
		return err
	}
	path := filepath.Join(root, "upstream.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	f, err := Parse(data)
	if err != nil {
		return err
	}
	if f.Pin(add.Pin) == nil {
		return fmt.Errorf("upstream.yaml has no pin %q", add.Pin)
	}
	for _, p := range f.Patches {
		if p.File == add.File {
			return fmt.Errorf("upstream.yaml already lists %s", add.File)
		}
	}
	// Each patch is one "- {file: ...}" line under "patches:".
	lines := strings.Split(string(data), "\n")
	at := -1
	in := false
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "patches:"):
			in, at = true, i+1
		case in && strings.HasPrefix(l, "  - {file: "):
			name := strings.TrimPrefix(l, "  - {file: ")
			name, _, _ = strings.Cut(name, ",")
			if strings.Trim(name, `"`) < add.File {
				at = i + 1
			}
		case in && l != "" && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "#"):
			in = false
		}
	}
	if at < 0 {
		return errors.New("upstream.yaml has no `patches:` list")
	}
	entry := fmt.Sprintf("  - {file: %s, pin: %s, what: %s, upstream_candidate: %s}", add.File, add.Pin, quote(add.What), quote(add.Candidate))
	lines = append(lines[:at], append([]string{entry}, lines[at:]...)...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return err
	}
	return Render(root)
}

// quote writes s as a YAML double-quoted scalar: a JSON string is one.
func quote(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
