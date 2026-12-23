// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cfn

import (
	"regexp"
	"sort"
	"strings"
)

// A schema's propertyTransform says how AWS rewrites a value it is given: a
// name is lower-cased, an ARN cut to its ID, an ID made an ARN. Read back,
// such a value differs from the declared one and is not drift. The
// expressions are JSONata; these are the forms most of them have, and one
// in any other form is left out (Schema.UnreadTransforms), so that value is
// compared as it is.
//
//	P                               the value itself
//	$lowercase(X), $uppercase(X)
//	$substringAfter(P, "s")         P when s is not in it
//	$split(P, "s")[-1]
//	$replace(P, /\s+$/, '')
//	$join(["r", P, "r"])            r a regular expression around the value
//	X $OR Y                         either
//
// A transform only widens what satisfies a declared value: the declared one
// still does, and it is what is sent.
type transform []form

// form is one alternative: what AWS makes of a value, or, for join, the
// expression what it makes matches.
type form struct {
	apply func(string) string
	join  []string // literal parts around the value, "" for the value
}

var (
	reCase      = regexp.MustCompile(`^\$(lowercase|uppercase)\((.*)\)$`)
	reAfter     = regexp.MustCompile(`^\$substringAfter\((\w+|\.), "([^"\\]+)"\)$`)
	reSplitLast = regexp.MustCompile(`^\$split\((\w+|\.), "([^"\\]+)"\)\[-1\]$`)
	reTrimEnd   = regexp.MustCompile(`^\$replace\((\w+|\.), /\\s\+\$/, ''\)$`)
	reJoin      = regexp.MustCompile(`^\$join\(\[(.*)\]\)$`)
	reJoinPart  = regexp.MustCompile(`^("((?:[^"\\]|\\.)*)"|\w+)(?:,\s*|$)`)
)

// parseTransform reads an expression over the property name; ok is false
// when any part of it is in a form not listed above.
func parseTransform(expr, name string) (transform, bool) {
	var out transform
	for _, alt := range strings.Split(expr, " $OR ") {
		f, ok := parseForm(strings.TrimSpace(alt), name)
		if !ok {
			return nil, false
		}
		out = append(out, f)
	}
	return out, true
}

func parseForm(e, name string) (form, bool) {
	self := func(s string) bool { return s == name || s == "." }
	if self(e) {
		return form{apply: func(v string) string { return v }}, true
	}
	if m := reCase.FindStringSubmatch(e); m != nil {
		inner, ok := parseForm(m[2], name)
		if !ok || inner.apply == nil {
			return form{}, false
		}
		to := strings.ToLower
		if m[1] == "uppercase" {
			to = strings.ToUpper
		}
		return form{apply: func(v string) string { return to(inner.apply(v)) }}, true
	}
	if m := reAfter.FindStringSubmatch(e); m != nil && self(m[1]) {
		return form{apply: func(v string) string {
			if _, after, found := strings.Cut(v, m[2]); found {
				return after
			}
			return v
		}}, true
	}
	if m := reSplitLast.FindStringSubmatch(e); m != nil && self(m[1]) {
		return form{apply: func(v string) string {
			if i := strings.LastIndex(v, m[2]); i >= 0 {
				return v[i+len(m[2]):]
			}
			return v
		}}, true
	}
	if m := reTrimEnd.FindStringSubmatch(e); m != nil && self(m[1]) {
		return form{apply: func(v string) string { return strings.TrimRight(v, " \t\r\n\f\v") }}, true
	}
	if m := reJoin.FindStringSubmatch(e); m != nil {
		return parseJoin(m[1], name)
	}
	return form{}, false
}

func parseJoin(parts, name string) (form, bool) {
	var join []string
	values := 0
	for parts != "" {
		m := reJoinPart.FindStringSubmatch(parts)
		if m == nil {
			return form{}, false
		}
		parts = parts[len(m[0]):]
		if m[1] == name {
			join = append(join, "")
			values++
			continue
		}
		if !strings.HasPrefix(m[1], `"`) || m[2] == "" {
			return form{}, false
		}
		join = append(join, unquote(m[2]))
	}
	f := form{join: join}
	// Exactly one value, or the expression would match more than it says.
	if values != 1 || f.expression("x") == nil {
		return form{}, false
	}
	return f, true
}

// unquote reads the escapes a JSONata string has in a regular expression.
func unquote(s string) string {
	return strings.NewReplacer(`\\`, `\`, `\/`, `/`, `\"`, `"`).Replace(s)
}

// expression is what a join makes of v: the whole of the value AWS returns
// must match it, and v itself is taken as it is written.
func (f form) expression(v string) *regexp.Regexp {
	var b strings.Builder
	for _, p := range f.join {
		if p == "" {
			p = regexp.QuoteMeta(v)
		}
		b.WriteString(p)
	}
	re, err := regexp.Compile("^(?:" + b.String() + ")$")
	if err != nil {
		return nil
	}
	return re
}

// satisfies reports whether observed is what AWS makes of desired.
func (t transform) satisfies(desired, observed any) bool {
	d, ok1 := desired.(string)
	o, ok2 := observed.(string)
	if !ok1 || !ok2 || d == "" {
		return false
	}
	for _, f := range t {
		if f.apply != nil {
			if f.apply(d) == o {
				return true
			}
			continue
		}
		if re := f.expression(d); re != nil && re.MatchString(o) {
			return true
		}
	}
	return false
}

// readTransforms gives each property its transform. A property is found by
// its pointer, through definitions; one shared by several pointers has the
// transform for all of them.
func (s *Schema) readTransforms() {
	for ptr, expr := range s.PropertyTransform {
		parts := strings.Split(strings.TrimPrefix(normalisePointer(ptr), "/properties/"), "/")
		name := parts[len(parts)-1]
		p := s.Root()
		for _, seg := range parts {
			if seg == "*" {
				if p, _ = s.Resolve(p); p != nil {
					p = p.Items
				}
			} else {
				p = s.ObjectProperties(p)[seg]
			}
			if p == nil {
				break
			}
		}
		t, ok := parseTransform(expr, name)
		if p == nil || !ok {
			s.unread = append(s.unread, ptr)
			continue
		}
		p.transform = t
	}
	sort.Strings(s.unread)
}

// UnreadTransforms are the properties AWS rewrites in a way not read here:
// a value it rewrites is taken for drift.
func (s *Schema) UnreadTransforms() []string { return s.unread }
