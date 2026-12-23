// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"sort"
	"strings"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/excluded"
)

// loadGaps reads why a resource neither side serves has no kind
// (cloudcontrol/excluded.yaml). It changes no count of what is covered. A
// kind added later makes its type's entry an error, so no reason outlives
// the gap it explains.
func (m *model) loadGaps(root string) error {
	r, err := excluded.Load(root)
	if err != nil {
		return err
	}
	byType := map[string]string{}
	for k, res := range m.cfn {
		byType[res.TypeName] = k
	}
	m.gaps = r
	return r.Check(func(typ string) bool { return byType[typ] != "" },
		func(typ string) bool { return m.served(byType[typ]) })
}

func (m *model) served(key string) bool { return len(m.official[key])+len(m.ours[key]) > 0 }

// gapNote is the resource row's note for a gap, or "". Notes are joined by
// ";", so a reason's own become commas.
func (m *model) gapNote(typ string) string {
	why := strings.ReplaceAll(m.gaps.Why(typ), ";", ",")
	switch {
	case why == "":
		return ""
	case m.gaps.NoKind[typ] != "":
		return "no kind: " + why
	}
	return "not yet: " + why
}

// gapSection lists the resources neither side serves: the ones that cannot
// be a kind by reason, and the open ones by service.
func gapSection(w func(string, ...any), m *model) {
	byWhy, open := map[string][]string{}, []string{}
	for _, k := range m.cfnKeys {
		if m.served(k) {
			continue
		}
		if why := m.gaps.NoKind[m.cfn[k].TypeName]; why != "" {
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
	w("**Cannot be a kind of its own (%d):**\n\n", len(m.gaps.NoKind))
	for _, why := range whys {
		w("- %s: %s.\n", why, codeList(byWhy[why]))
	}
	w("\n**Open (%d).** Each could be a kind; `resources.csv` has what it waits on (`not yet:`) where that is known: %s.\n\n", len(open), codeList(open))
}
