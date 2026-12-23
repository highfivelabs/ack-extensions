// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

// exclusions is cloudcontrol/excluded.yaml: why a CloudFormation type that
// neither side serves has no kind. It changes no count of what is covered.
type exclusions struct {
	// NoKind is the types that cannot be a kind of their own.
	NoKind []struct {
		Why   string   `json:"why"`
		Types []string `json:"types"`
	} `json:"noKind"`
	// Types is the ones that could be, with what they wait on.
	Types map[string]string `json:"types"`
}

// gapReasons is the two lists by resource key ("service/Name").
type gapReasons struct{ noKind, notYet map[string]string }

func loadExclusions(c config) (*exclusions, error) {
	p := filepath.Join(c.root, "cloudcontrol", "excluded.yaml")
	b, err := readFile(p)
	if err != nil {
		return nil, err
	}
	var x exclusions
	if err := yaml.UnmarshalStrict(b, &x); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return &x, nil
}

// reasons is each entry by resource key. An entry must name a type of the
// schemas that has no kind, once, and give a reason; a kind added later
// makes its entry an error, so no reason outlives the gap it explains.
func (x *exclusions) reasons(cfn map[string]*cfnResource, served func(key string) bool) (gapReasons, error) {
	byType := map[string]string{}
	for k, r := range cfn {
		byType[r.TypeName] = k
	}
	out := gapReasons{noKind: map[string]string{}, notYet: map[string]string{}}
	add := func(to map[string]string, typ, why string) error {
		why = strings.TrimSpace(why)
		k, ok := byType[typ]
		switch {
		case why == "":
			return fmt.Errorf("excluded.yaml: %s needs a reason", typ)
		case !ok:
			return fmt.Errorf("excluded.yaml: no CloudFormation resource %s", typ)
		case served(k):
			return fmt.Errorf("excluded.yaml: %s has a kind; remove its line", typ)
		case out.noKind[k] != "" || out.notYet[k] != "":
			return fmt.Errorf("excluded.yaml: %s is listed twice", typ)
		}
		to[k] = why
		return nil
	}
	for _, g := range x.NoKind {
		if len(g.Types) == 0 {
			return out, fmt.Errorf("excluded.yaml: noKind %q names no types", g.Why)
		}
		for _, typ := range g.Types {
			if err := add(out.noKind, typ, g.Why); err != nil {
				return out, err
			}
		}
	}
	for typ, why := range x.Types {
		if err := add(out.notYet, typ, why); err != nil {
			return out, err
		}
	}
	return out, nil
}

// note is the resource row's note for a gap, or "". Notes are joined by
// ";", so a reason's own become commas.
func (g gapReasons) note(key string) string {
	if why := g.noKind[key]; why != "" {
		return "no kind: " + strings.ReplaceAll(why, ";", ",")
	}
	if why := g.notYet[key]; why != "" {
		return "not yet: " + strings.ReplaceAll(why, ";", ",")
	}
	return ""
}

// gapSection lists the resources neither side serves: the ones that cannot
// be a kind by reason, and the open ones by service.
func gapSection(w func(string, ...any), m *model) {
	byWhy, open := map[string][]string{}, []string{}
	for _, k := range m.cfnKeys {
		if len(m.official[k])+len(m.ours[k]) > 0 {
			continue
		}
		if why := m.gaps.noKind[k]; why != "" {
			byWhy[why] = append(byWhy[why], k)
		} else {
			open = append(open, k)
		}
	}
	var whys []string
	for why := range byWhy {
		whys = append(whys, why)
	}
	sort.Strings(whys)
	w("## Resources with no kind\n\n")
	w("Every one of these still counts as uncovered in every total: a reason explains a gap, it never closes one. The reasons are in [`cloudcontrol/excluded.yaml`](../../cloudcontrol/excluded.yaml), and the generator refuses one for a resource that has a kind.\n\n")
	w("**Cannot be a kind of its own (%d):**\n\n", len(m.gaps.noKind))
	for _, why := range whys {
		w("- %s: %s.\n", why, codeList(byWhy[why]))
	}
	w("\n**Open (%d).** Each could be a kind; `resources.csv` has what it waits on (`not yet:`) where that is known: %s.\n\n", len(open), codeList(open))
}
