// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"sort"
	"strings"
)

// Distinct counting (HFL-918), the same rule as config-connector-extensions
// and aso-extensions. attributes.csv has one row per path, so a definition
// used in several places is in it once per place. The headline figures count
// each field once per service instead: by its identity (attr.Ident), the
// schema that declares it and the path inside it.
//
//   - A definition is named by its name and its shape (defKey): CloudFormation
//     repeats a definition in every resource type that uses it, so two types of
//     a service whose definitions of one name have the same properties share
//     it. The identity shows it as the first type that has it:
//     AWS::EC2::LaunchTemplate#Ebs.VolumeSize. A top-level property's schema is
//     its resource type: AWS::EC2::Instance.ImageId.
//   - A small definition, one with at most valueLeaves leaves wherever it is
//     used in the service (a Tag, a key and value pair, a reference), is a
//     value, not a record: its fields count at each place it is used, under the
//     schema that uses it.
//   - A definition its parent schema uses for more than one field (a
//     schema's two sibling fields of one type) does not anchor either: those
//     uses count under the parent, Parent.field.x, so two settings stay two.
//     Reuse under different parents still collapses.
//   - An identity is covered when any of its paths in the service is: official
//     when an official kind covers one of them, else ours beyond official when
//     one of ours does, else uncovered.
//   - It is counted under one resource, its owner: the resource where it sits
//     at the fewest path segments, then the first resource (resources.csv
//     order), then by path.
//   - A path inside an embedded child collection, an array whose items have
//     the shape of another resource type's properties in the service, never
//     owns an identity: the field counts under the child resource, not also
//     the parent.
//
// The per-path counts are kept beside the distinct ones.

type identAnchor struct{ ref, base string }

// valueLeaves: a definition with at most this many leaves is a value.
const valueLeaves = 3

// identOf is the identity of the leaf at path: the innermost anchor entered
// strictly above it, and the rest of the path.
func identOf(anchors []identAnchor, path string, show func(string) string) string {
	for i := len(anchors) - 1; i >= 0; i-- {
		a := anchors[i]
		if len(path) <= len(a.base) || !strings.HasPrefix(path, a.base) {
			continue
		}
		rel := path[len(a.base):]
		if strings.HasPrefix(rel, ".") {
			return show(a.ref) + rel
		}
		if a.base == "" {
			return show(a.ref) + "." + rel
		}
		return show(a.ref) + rel
	}
	return "" // no schema: countDistinct falls back to the resource and path
}

func pathSegments(p string) int { return strings.Count(p, ".") + 1 }

// distinctOwner is the counted occurrence of one identity.
type distinctOwner struct {
	row      int // index into results.attrs
	segs     int
	embedded bool
	off, our bool
}

// countDistinct sets attr.Ident on every attribute, marks the counted rows,
// and fills the distinct figures of the resource and service rows. byRes are
// the resources in m.cfnKeys order with the index range of their attrs rows.
func (r *results) countDistinct(m *model, spans map[string][2]int) {
	r.counted = make([]bool, len(r.attrs))
	r.embedded = make([]string, len(r.attrs))
	bySvc := map[string][]string{}
	for _, k := range m.cfnKeys {
		bySvc[m.cfn[k].Service] = append(bySvc[m.cfn[k].Service], k)
	}
	for _, svc := range m.services {
		keys := bySvc[svc]
		// The first type that has each definition, for display; the leaves of
		// each definition at its largest use.
		first := map[string]string{}
		leaves := map[string]int{}
		bodies := map[string][]string{}
		type use struct{ parent, ref string }
		fields := map[use]map[string]bool{}
		for _, k := range keys {
			res := m.cfn[k]
			bodies[res.Body] = append(bodies[res.Body], k)
			type occ struct{ ref, base string }
			n := map[occ]int{}
			for _, a := range res.Attrs {
				for j, an := range a.Anchors {
					if _, ok := first[an.ref]; !ok {
						first[an.ref] = res.TypeName
					}
					if len(a.Path) > len(an.base) {
						n[occ{an.ref, an.base}]++
					}
					if j > 0 {
						u := use{a.Anchors[j-1].ref, an.ref}
						if fields[u] == nil {
							fields[u] = map[string]bool{}
						}
						fields[u][strings.TrimPrefix(an.base[len(a.Anchors[j-1].base):], ".")] = true
					}
				}
			}
			for o, c := range n {
				if c > leaves[o.ref] {
					leaves[o.ref] = c
				}
			}
		}
		show := func(ref string) string {
			name, _, ok := strings.Cut(ref, "~")
			if !ok {
				return ref // a resource type
			}
			return first[ref] + "#" + name
		}
		owners := map[string]*distinctOwner{}
		var order []string
		for _, k := range keys {
			sp := spans[k]
			for i := sp[0]; i < sp[1]; i++ {
				ar := &r.attrs[i]
				var keep []identAnchor
				for j, an := range ar.a.Anchors {
					if j == 0 || leaves[an.ref] > valueLeaves && len(fields[use{ar.a.Anchors[j-1].ref, an.ref}]) < 2 {
						keep = append(keep, an)
					}
				}
				ar.a.Ident = identOf(keep, ar.a.Path, show)
				if ar.a.Ident == "" {
					ar.a.Ident = k + "#" + ar.a.Path
				}
				child := ""
				for _, it := range ar.a.Items {
					_, shape, _ := strings.Cut(it, "~")
					for _, b := range bodies[shape] {
						if b != k {
							child = b
							break
						}
					}
					if child != "" {
						break
					}
				}
				r.embedded[i] = child
				o := ar.covered == byOfficial || ar.covered == byBoth
				u := ar.covered == byOurs || ar.covered == byBoth
				cand := &distinctOwner{row: i, segs: pathSegments(ar.a.Path), embedded: child != ""}
				cur := owners[ar.a.Ident]
				if cur == nil {
					cand.off, cand.our = o, u
					owners[ar.a.Ident] = cand
					order = append(order, ar.a.Ident)
					continue
				}
				cur.off = cur.off || o
				cur.our = cur.our || u
				if cand.embedded != cur.embedded && !cand.embedded || cand.embedded == cur.embedded && cand.segs < cur.segs {
					cur.row, cur.segs, cur.embedded = cand.row, cand.segs, cand.embedded
				}
			}
		}
		for _, id := range order {
			ow := owners[id]
			r.counted[ow.row] = true
			ar := r.attrs[ow.row]
			rr := r.resIndex[ar.service+"/"+ar.resource]
			sv := r.svcIndex[ar.service]
			rr.dTotal++
			sv.dTotal++
			switch {
			case ow.off:
				rr.dOfficial++
				sv.dOfficial++
			case ow.our:
				rr.dOursBeyond++
				sv.dOursBeyond++
			default:
				rr.dUncov++
				sv.dUncov++
			}
		}
	}
	for _, sv := range r.svcs {
		r.total.dTotal += sv.dTotal
		r.total.dOfficial += sv.dOfficial
		r.total.dOursBeyond += sv.dOursBeyond
		r.total.dUncov += sv.dUncov
	}
	// Notes on the parent of an embedded child collection.
	for k, sp := range spans {
		n := map[string]int{}
		for i := sp[0]; i < sp[1]; i++ {
			if c := r.embedded[i]; c != "" {
				n[c]++
			}
		}
		if len(n) == 0 {
			continue
		}
		rr := r.resIndex[k]
		var cs []string
		for c := range n {
			cs = append(cs, c)
		}
		sort.Strings(cs)
		for _, c := range cs {
			rr.notes = append(rr.notes, "embedded-child="+c+":"+itoa(n[c]))
		}
	}
}

// distinct is s with the attribute figures replaced by the distinct ones,
// for the bars and tables that show the headline.
func (s svcRow) distinct() svcRow {
	s.attrTotal, s.attrOfficial, s.attrOursBeyond, s.attrUncov = s.dTotal, s.dOfficial, s.dOursBeyond, s.dUncov
	return s
}

func distinctRows(in []tierRow) []tierRow {
	out := make([]tierRow, len(in))
	for i, t := range in {
		t.svcRow = t.svcRow.distinct()
		out[i] = t
	}
	return out
}

// distinctCols are the distinct columns appended to every rollup CSV.
var distinctCols = []string{"attributes_distinct_total", "attributes_distinct_official", "attributes_distinct_ours_beyond", "attributes_distinct_uncovered", "pct_distinct_official", "pct_distinct_ours_beyond", "pct_distinct_uncovered"}

func (s svcRow) distinctCSV() []string {
	return []string{itoa(s.dTotal), itoa(s.dOfficial), itoa(s.dOursBeyond), itoa(s.dUncov), pct1(s.dOfficial, s.dTotal), pct1(s.dOursBeyond, s.dTotal), pct1(s.dUncov, s.dTotal)}
}
