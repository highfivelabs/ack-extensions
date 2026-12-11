// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Command upstream-yaml checks upstream.yaml on its own (pins, pull
// requests, patches, copied files; that the patch files and copied paths
// exist) and against UPSTREAM.md's tables, whose patch table it renders
// from upstream.yaml.
//
// pins/ is a copy of highfivelabs/factory's internal/pins (the factory's
// daily watch reads upstream.yaml with the same code); change it there and
// copy it here. This is its own Go module, so it builds without the
// upstream checkout the repository's module needs.
//
//	go run . [REPO_ROOT]          check (default ../..)
//	go run . render [REPO_ROOT]   rewrite UPSTREAM.md's patch table
//	go run . add REPO_ROOT FILE PIN WHAT CANDIDATE
//	                              list a patch file and render
package main

import (
	"fmt"
	"os"

	"upstreamyaml/pins"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "upstream-yaml:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	root := "../.."
	switch {
	case len(args) == 6 && args[0] == "add":
		return pins.AddPatch(args[1], pins.Patch{File: args[2], Pin: args[3], What: args[4], Candidate: args[5]})
	case len(args) >= 1 && args[0] == "render":
		if len(args) > 1 {
			root = args[1]
		}
		return pins.Render(root)
	case len(args) == 1:
		root = args[0]
	case len(args) > 1:
		return fmt.Errorf("usage: upstream-yaml [REPO_ROOT] | render [REPO_ROOT] | add REPO_ROOT FILE PIN WHAT CANDIDATE")
	}
	p, err := pins.Check(root)
	if err != nil {
		return err
	}
	if len(p) > 0 {
		fmt.Fprintln(os.Stderr, "upstream.yaml and UPSTREAM.md disagree:")
		for _, s := range p {
			fmt.Fprintln(os.Stderr, "  "+s)
		}
		os.Exit(1)
	}
	fmt.Println("ok: upstream.yaml agrees with UPSTREAM.md")
	return nil
}
