// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Coverage of one attribute.
const (
	byNone     = "none"
	byOfficial = "official"
	byOurs     = "ours"
	byBoth     = "both"
)

type attrRow struct {
	service, resource string
	a                 attr
	covered           string
	officialPath      string
	oursPath          string
}

type resRow struct {
	service, resource string
	total             int
	officialKinds     []string
	official          int
	oursKinds         []string
	oursBeyond        int
	uncovered         int
	fromPR            bool
	oursBeyondPR      int // of oursBeyond, covered only by kinds copied from an unreleased upstream PR
	notes             []string
	outside           bool
	// distinct (distinct.go)
	dTotal, dOfficial, dOursBeyond, dUncov int
}

type svcRow struct {
	oursBeyondPR                                       int
	service                                            string
	resTotal, resOfficial, resOursBeyond               int
	attrTotal, attrOfficial, attrOursBeyond, attrUncov int // per path
	// distinct (distinct.go): the headline figures
	dTotal, dOfficial, dOursBeyond, dUncov int
}

func (s svcRow) pct(n int) float64 {
	if s.attrTotal == 0 {
		return 0
	}
	return float64(n) * 100 / float64(s.attrTotal)
}

// pct1 formats a percentage with one decimal, rounding half up on the
// integer count so the same inputs always give the same text.
func pct1(n, total int) string {
	if total == 0 {
		return "0.0"
	}
	tenths := (n*1000*2 + total) / (total * 2) // round half up
	return fmt.Sprintf("%d.%d", tenths/10, tenths%10)
}

type results struct {
	attrs    []attrRow
	res      []resRow
	svcs     []svcRow
	total    svcRow
	outside  []resRow
	svcIndex map[string]*svcRow
	resIndex map[string]*resRow // "service/Name", the denominator's rows
	// counted marks the attrs rows that count distinctly; embedded names the
	// child resource of a row inside an embedded child collection.
	counted  []bool
	embedded []string
	priority map[string]priorityEntry // service to tier and category, from priority.csv
	// The Terraform estimate (terraform.go): every aws row, by service, and
	// the sum of every row (services the dashboard no longer has included).
	tfRows  []tfRow
	tf      map[string]tfCounts
	tfTotal tfCounts
}

func (m *model) compute() *results {
	r := &results{svcIndex: map[string]*svcRow{}, priority: m.priority, tfRows: m.terraform, tf: map[string]tfCounts{}}
	for _, t := range m.terraform {
		c := r.tf[t.service]
		c.add(t.tfCounts)
		r.tf[t.service] = c
		r.tfTotal.add(t.tfCounts)
	}
	for _, s := range m.services {
		r.svcs = append(r.svcs, svcRow{service: s})
	}
	for i := range r.svcs {
		r.svcIndex[r.svcs[i].service] = &r.svcs[i]
	}
	spans := map[string][2]int{}
	for _, key := range m.cfnKeys {
		res := m.cfn[key]
		start := len(r.attrs)
		offs, ours := m.official[key], m.ours[key]
		rr := resRow{service: res.Service, resource: res.Name, total: len(res.Attrs)}
		for _, cv := range offs {
			rr.officialKinds = append(rr.officialKinds, cv.Kind)
		}
		for _, cv := range ours {
			rr.oursKinds = append(rr.oursKinds, cv.Label())
			if cv.PR != "" {
				rr.fromPR = true
			}
		}
		sort.Strings(rr.officialKinds)
		sort.Strings(rr.oursKinds)
		for _, ca := range res.Attrs {
			k := ca.key()
			op, up := paths(offs, k), paths(ours, k)
			ar := attrRow{service: res.Service, resource: res.Name, a: ca, officialPath: op, oursPath: up}
			switch {
			case op != "" && up != "":
				ar.covered = byBoth
				rr.official++
			case op != "":
				ar.covered = byOfficial
				rr.official++
			case up != "":
				ar.covered = byOurs
				rr.oursBeyond++
				if allPR(ours, k) {
					rr.oursBeyondPR++
				}
			default:
				ar.covered = byNone
				rr.uncovered++
			}
			r.attrs = append(r.attrs, ar)
		}
		// Notes.
		for _, cv := range ours {
			if _, folded := m.maps.Ours[cv.Svc+"/"+cv.Kind]; folded && !sameName(cv.Kind, res.Name) {
				rr.notes = append(rr.notes, fmt.Sprintf("ours %s covers a property of this resource", cv.Kind))
			}
			if cv.PR != "" {
				rr.notes = append(rr.notes, fmt.Sprintf("ours %s copied from %s", cv.Kind, cv.PR))
			}
			if cv.CloudControl && cv.Unproven != "" {
				rr.notes = append(rr.notes, fmt.Sprintf("ours %s unproven on fake: %s", cv.Label(), cv.Unproven))
			}
		}
		if n := unmappedCount(offs); n > 0 {
			rr.notes = append(rr.notes, fmt.Sprintf("official_unmapped=%d", n))
		}
		if n := unmappedCount(ours); n > 0 {
			rr.notes = append(rr.notes, fmt.Sprintf("ours_unmapped=%d", n))
		}
		if n, ok := m.maps.Notes[key]; ok {
			rr.notes = append(rr.notes, n)
		}
		if n := m.gapNote(res.TypeName); n != "" {
			rr.notes = append(rr.notes, n)
		}
		r.res = append(r.res, rr)
		spans[key] = [2]int{start, len(r.attrs)}

		sv := r.svcIndex[res.Service]
		sv.resTotal++
		sv.attrTotal += rr.total
		sv.attrOfficial += rr.official
		sv.attrOursBeyond += rr.oursBeyond
		sv.oursBeyondPR += rr.oursBeyondPR
		sv.attrUncov += rr.uncovered
		switch {
		case len(offs) > 0:
			sv.resOfficial++
		case len(ours) > 0:
			sv.resOursBeyond++
		}
	}
	// Outside the denominator.
	for _, list := range []struct {
		covs  []*cov
		ours  bool
		label string
	}{{m.outsideOfficial, false, "official"}, {m.outsideOurs, true, "ours"}} {
		for _, cv := range list.covs {
			rr := resRow{service: m.cfnService(cv.Svc), resource: cv.Kind, outside: true}
			if list.ours {
				rr.oursKinds = []string{cv.Kind}
				rr.fromPR = cv.PR != ""
			} else {
				rr.officialKinds = []string{cv.Kind}
			}
			rr.notes = []string{outside, fmt.Sprintf("%s_crd_attributes=%d", list.label, len(cv.CRD.Attrs))}
			r.outside = append(r.outside, rr)
		}
	}
	for _, sv := range r.svcs {
		r.total.resTotal += sv.resTotal
		r.total.resOfficial += sv.resOfficial
		r.total.resOursBeyond += sv.resOursBeyond
		r.total.attrTotal += sv.attrTotal
		r.total.attrOfficial += sv.attrOfficial
		r.total.attrOursBeyond += sv.attrOursBeyond
		r.total.oursBeyondPR += sv.oursBeyondPR
		r.total.attrUncov += sv.attrUncov
	}
	r.total.service = "_total"
	r.resIndex = map[string]*resRow{}
	for i := range r.res {
		r.resIndex[r.res[i].service+"/"+r.res[i].resource] = &r.res[i]
	}
	r.countDistinct(m, spans)
	// Rows of resources.csv: the denominator's rows and the outside rows, by service then resource.
	all := append(append([]resRow(nil), r.res...), r.outside...)
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].service != all[j].service {
			return all[i].service < all[j].service
		}
		return strings.ToLower(all[i].resource) < strings.ToLower(all[j].resource)
	})
	r.res = all
	return r
}

// allPR reports whether every ours kind covering the attribute is copied from
// an unreleased upstream pull request.
func allPR(covs []*cov, key string) bool {
	any := false
	for _, cv := range covs {
		if _, ok := cv.Match[key]; ok {
			if cv.PR == "" {
				return false
			}
			any = true
		}
	}
	return any
}

func sameName(kind, resource string) bool { return normName(kind) == normName(resource) }

func unmappedCount(covs []*cov) int {
	n := 0
	for _, c := range covs {
		n += len(c.Unmapped)
	}
	return n
}

// paths joins the CRD paths covering a CloudFormation attribute key, as
// spec.<path>, prefixed by the kind when more than one kind covers.
func paths(covs []*cov, key string) string {
	var out []string
	for _, cv := range covs {
		if p, ok := cv.Match[key]; ok {
			if len(covs) > 1 {
				out = append(out, cv.Kind+":spec."+p)
			} else {
				out = append(out, "spec."+p)
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, ";")
}

func writeCSV(rows [][]string) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.WriteAll(rows)
	return b.Bytes()
}

func (r *results) servicesCSV() []byte {
	rows := [][]string{{"service", "resources_total", "resources_official", "resources_ours_beyond", "attributes_total", "attributes_official", "attributes_ours_beyond", "attributes_uncovered", "pct_official", "pct_ours_beyond", "pct_uncovered"}}
	rows[0] = append(rows[0], distinctCols...)
	for _, s := range r.svcs {
		rows = append(rows, append([]string{s.service, itoa(s.resTotal), itoa(s.resOfficial), itoa(s.resOursBeyond), itoa(s.attrTotal), itoa(s.attrOfficial), itoa(s.attrOursBeyond), itoa(s.attrUncov),
			pct1(s.attrOfficial, s.attrTotal), pct1(s.attrOursBeyond, s.attrTotal), pct1(s.attrUncov, s.attrTotal)}, s.distinctCSV()...))
	}
	return writeCSV(rows)
}

func (r *results) resourcesCSV() []byte {
	rows := [][]string{{"service", "resource", "attributes_total", "official_kinds", "attributes_official", "ours_kinds", "attributes_ours_beyond", "attributes_uncovered", "ours_from_upstream_pr", "notes",
		"attributes_distinct_total", "attributes_distinct_official", "attributes_distinct_ours_beyond", "attributes_distinct_uncovered"}}
	for _, x := range r.res {
		rows = append(rows, []string{x.service, x.resource, itoa(x.total), strings.Join(x.officialKinds, ";"), itoa(x.official), strings.Join(x.oursKinds, ";"), itoa(x.oursBeyond), itoa(x.uncovered),
			strconv.FormatBool(x.fromPR), strings.Join(x.notes, ";"), itoa(x.dTotal), itoa(x.dOfficial), itoa(x.dOursBeyond), itoa(x.dUncov)})
	}
	return writeCSV(rows)
}

// attributesCSV returns the attribute rows of the given services.
func (r *results) attributesCSV(filter func(service string) bool) []byte {
	rows := [][]string{{"service", "resource", "attribute", "type", "required", "covered_by", "official_path", "ours_path", "identity", "counted"}}
	for i, a := range r.attrs {
		if filter != nil && !filter(a.service) {
			continue
		}
		rows = append(rows, []string{a.service, a.resource, a.a.Path, a.a.Type, strconv.FormatBool(a.a.Required), a.covered, a.officialPath, a.oursPath, a.a.Ident, strconv.FormatBool(r.counted[i])})
	}
	return writeCSV(rows)
}

func itoa(n int) string { return strconv.Itoa(n) }
