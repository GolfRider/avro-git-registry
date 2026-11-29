package avroschema

import (
	"fmt"
	"sort"
)

// ParseSchema parses one schema file outside a schema tree, for tools that
// compare or inspect loose files. It fills Fingerprint, Canonical, Raw and
// EventType (from cfg's event-type attribute, "" if absent); path and
// version fields are left empty. It does not apply the load rules.
func ParseSchema(raw []byte, cfg Config) (*Schema, error) {
	a, err := parseSchema(raw)
	if err != nil {
		return nil, fmt.Errorf("avroschema: %w", err)
	}
	attr := cfg.EventTypeAttribute
	if attr == "" {
		attr = DefaultEventTypeAttribute
	}
	et, _ := a.info.props[attr].(string)
	return &Schema{
		EventType:   et,
		Fingerprint: a.fingerprint(),
		Canonical:   a.canonical(),
		Raw:         raw,
		avro:        a,
	}, nil
}

// CheckAppendOnly applies the evolution policy (DESIGN.md Section 6): next
// may only append fields with defaults to prev. All checks run; every
// violation is returned (rules C1–C7, Path = next.Path). An empty result
// means next is a valid next minor of prev.
func CheckAppendOnly(prev, next *Schema) []Violation {
	if prev == nil || next == nil || prev.avro == nil || next.avro == nil {
		path := ""
		if next != nil {
			path = next.Path
		}
		return []Violation{{Rule: "C1", Path: path, Msg: "schemas must come from Load or ParseSchema"}}
	}
	issues := appendOnly(prev.avro, next.avro, prev.EventType, next.EventType, checkCompat)
	for i := range issues {
		issues[i].Path = next.Path
	}
	return issues
}

// appendOnly implements CheckAppendOnly. compat is the library check used by
// C7 (a parameter so tests can exercise the disagreement path).
func appendOnly(prev, next *avroSchema, prevET, nextET string, compat func(writer, reader *avroSchema) error) []Violation {
	var vs []Violation
	add := func(rule, format string, args ...any) {
		vs = append(vs, Violation{Rule: rule, Msg: fmt.Sprintf(format, args...)})
	}
	p, n := &prev.info, &next.info

	if p.kind != "record" || n.kind != "record" {
		add("C1", "both schemas must be records (got %q and %q)", p.kind, n.kind)
		return vs
	}

	// C1: same record full name.
	if p.fullName != n.fullName {
		add("C1", "record full name changed from %q to %q (a rename or new namespace is a new major)", p.fullName, n.fullName)
	}

	// Fields are matched by name, so messages name the field that actually
	// changed (a removal does not make every later field look wrong).
	prevIdx := make(map[string]int, len(p.fields))
	for i, f := range p.fields {
		prevIdx[f.name] = i
	}
	nextIdx := make(map[string]int, len(n.fields))
	for i, f := range n.fields {
		nextIdx[f.name] = i
	}

	// C2: every existing field kept at its position; new fields only at
	// the end (a new field inserted earlier shows up as moved fields).
	for i, pf := range p.fields {
		j, ok := nextIdx[pf.name]
		switch {
		case !ok:
			add("C2", "field %q was removed", pf.name)
		case j != i:
			add("C2", "field %q moved from position %d to %d: existing fields keep their position and new fields go at the end", pf.name, i+1, j+1)
		}
	}

	// C3: each existing field identical after normalization.
	for _, pf := range p.fields {
		if j, ok := nextIdx[pf.name]; ok && n.fields[j].normalized != pf.normalized {
			add("C3", "field %q changed: was %s, now %s", pf.name, pf.normalized, n.fields[j].normalized)
		}
	}

	// C4: every named type of prev (except the top-level record, which C2/C3
	// cover) is unchanged in next.
	names := make([]string, 0, len(p.namedTypes))
	for name := range p.namedTypes {
		if name != p.fullName {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		nt, ok := n.namedTypes[name]
		switch {
		case !ok:
			add("C4", "named type %q was removed", name)
		case nt.normalized != p.namedTypes[name].normalized:
			add("C4", "named type %q changed: was %s, now %s", name, p.namedTypes[name].normalized, nt.normalized)
		}
	}

	// C5: every new field has a default.
	for _, nf := range n.fields {
		if _, existed := prevIdx[nf.name]; !existed && !nf.hasDefault {
			add("C5", "new field %q has no default", nf.name)
		}
	}

	// C6: eventType unchanged.
	if prevET != nextET {
		add("C6", "eventType changed from %q to %q", prevET, nextET)
	}

	// C7: second opinion from the library, both directions, only when the
	// policy itself passed.
	if len(vs) == 0 {
		if err := compat(prev, next); err != nil {
			add("C7", "policy and library disagree: data written with the previous minor cannot be read with this one: %v", err)
		}
		if err := compat(next, prev); err != nil {
			add("C7", "policy and library disagree: data written with this minor cannot be read with the previous one: %v", err)
		}
	}
	return vs
}
