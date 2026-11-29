package avroschema

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Version is a schema version: major.minor.
type Version struct{ Major, Minor int }

// String returns "major.minor".
func (v Version) String() string { return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) }

// ErrInvalidVersion is returned by ParseVersion for a malformed version.
var ErrInvalidVersion = errors.New("avroschema: invalid version")

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// ParseVersion parses "<major>.<minor>" with the same rule as schema file
// names: digits only, no leading zeros, major ≥ 1. "1.2" is valid; "v1.2",
// "1", "1.2.0", "01.2" and " 1.2" are not. Use it for versions in config.
func ParseVersion(s string) (Version, error) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("%w %q: want <major>.<minor>, e.g. 1.2", ErrInvalidVersion, s)
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	switch {
	case err1 != nil || err2 != nil:
		return Version{}, fmt.Errorf("%w %q: number too large", ErrInvalidVersion, s)
	case major == 0:
		return Version{}, fmt.Errorf("%w %q: major must be ≥ 1", ErrInvalidVersion, s)
	}
	return Version{Major: major, Minor: minor}, nil
}

// less orders versions by major, then minor.
func (v Version) less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	return v.Minor < o.Minor
}

// Config holds per-repo settings. The zero value is valid.
type Config struct {
	// NamespacePrefix, if set, is required at the start of every record
	// namespace (matched on dot boundaries), e.g. "com.example".
	NamespacePrefix string `json:"namespacePrefix,omitempty"`
	// EventTypeAttribute is the schema attribute naming the event.
	// Default "eventType".
	EventTypeAttribute string `json:"eventTypeAttribute,omitempty"`
	// Envelope lists fields every schema must have, with exactly these types.
	Envelope []EnvelopeField `json:"envelope,omitempty"`
}

// EnvelopeField is a required top-level field.
type EnvelopeField struct {
	// Name is the field name.
	Name string `json:"name"`
	// Type is the exact Avro type JSON, compared after normalization, and
	// interpreted as if written inside each schema's namespace.
	Type json.RawMessage `json:"type"`
}

// DefaultEventTypeAttribute is the attribute used when
// Config.EventTypeAttribute is empty.
const DefaultEventTypeAttribute = "eventType"

// Schema is one loaded, validated schema version. Treat it as read-only:
// it is shared by every reader of the Set.
type Schema struct {
	// Producer is the top-level directory that owns the event.
	Producer string
	// EventName is the record name, directory name and file prefix.
	EventName string
	// EventType is the value of the event-type attribute.
	EventType string
	// Version is the major.minor version from the file name.
	Version Version
	// Path is the slash-separated path relative to the schema root.
	Path string
	// Fingerprint is the CRC-64-AVRO fingerprint of Canonical.
	Fingerprint Fingerprint
	// Canonical is the Parsing Canonical Form. Do not modify.
	Canonical []byte
	// Raw is the original file content. Do not modify.
	Raw []byte

	avro *avroSchema
}

// Set is an immutable, validated collection of schemas, safe for
// concurrent use. A nil *Set behaves as an empty set.
type Set struct {
	all       []*Schema // sorted by path
	byFP      map[Fingerprint]*Schema
	byVersion map[string]map[Version]*Schema // EventName → version
}

// ByFingerprint returns the schema with fingerprint fp.
func (s *Set) ByFingerprint(fp Fingerprint) (*Schema, bool) {
	if s == nil {
		return nil, false
	}
	sc, ok := s.byFP[fp]
	return sc, ok
}

// Get returns the schema for an EventName and version.
func (s *Set) Get(eventName string, v Version) (*Schema, bool) {
	if s == nil {
		return nil, false
	}
	sc, ok := s.byVersion[eventName][v]
	return sc, ok
}

// All returns every schema, sorted by path. The slice is a fresh copy.
func (s *Set) All() []*Schema {
	if s == nil {
		return nil
	}
	out := make([]*Schema, len(s.all))
	copy(out, s.all)
	return out
}

// Violation is one broken rule.
type Violation struct {
	// Rule is the rule ID, e.g. "L5" (DESIGN.md Section 5).
	Rule string
	// Path is the file or directory the violation is about.
	Path string
	// Msg explains the problem.
	Msg string
}

// String formats the violation as "RULE  path  message".
func (v Violation) String() string { return v.Rule + "  " + v.Path + "  " + v.Msg }

// LoadError reports every rule violation found by Load, sorted by path,
// then rule, then message.
type LoadError struct {
	// Violations is never empty.
	Violations []Violation
}

// Error lists all violations, one per line.
func (e *LoadError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "avroschema: %d violations", len(e.Violations))
	for _, v := range e.Violations {
		b.WriteString("\n")
		b.WriteString(v.String())
	}
	return b.String()
}

// ConfigError reports an invalid Config.
type ConfigError struct {
	// Msg describes the problem.
	Msg string
	// Err is the underlying cause, if any.
	Err error
}

// Error implements error.
func (e *ConfigError) Error() string {
	if e.Err != nil {
		return "avroschema: invalid config: " + e.Msg + ": " + e.Err.Error()
	}
	return "avroschema: invalid config: " + e.Msg
}

// Unwrap returns the underlying cause.
func (e *ConfigError) Unwrap() error { return e.Err }

var (
	producerRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	eventNameRE = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	avscRE      = regexp.MustCompile(`^([A-Z][A-Za-z0-9]*)-(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.avsc$`)
	retiredRE   = regexp.MustCompile(`^([A-Z][A-Za-z0-9]*)-(0|[1-9][0-9]*)\.retired$`)
	nsSegmentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Load reads every schema under fsys, checks all load-time rules, and
// returns the validated Set. If any rule is broken it returns a *LoadError
// listing every violation. An invalid cfg gives a *ConfigError; a file
// system failure gives a wrapped I/O error.
func Load(fsys fs.FS, cfg Config) (*Set, error) {
	cfg, err := validateConfig(cfg)
	if err != nil {
		return nil, err
	}
	l := &loader{fsys: fsys, cfg: cfg, envelopeCache: map[string][]envelopeNorm{}}
	if err := fs.WalkDir(fsys, ".", l.visit); err != nil {
		return nil, fmt.Errorf("avroschema: read schema root: %w", err)
	}
	if err := l.checkFiles(); err != nil {
		return nil, err
	}
	l.checkCrossFile()
	if len(l.violations) > 0 {
		sortViolations(l.violations)
		return nil, &LoadError{Violations: l.violations}
	}
	return l.buildSet(), nil
}

func validateConfig(cfg Config) (Config, error) {
	if cfg.EventTypeAttribute == "" {
		cfg.EventTypeAttribute = DefaultEventTypeAttribute
	}
	switch cfg.EventTypeAttribute {
	case "type", "name", "namespace", "fields", "doc", "aliases":
		return cfg, &ConfigError{Msg: fmt.Sprintf("eventTypeAttribute %q is a reserved Avro attribute", cfg.EventTypeAttribute)}
	}
	if cfg.NamespacePrefix != "" {
		for _, seg := range strings.Split(cfg.NamespacePrefix, ".") {
			if !nsSegmentRE.MatchString(seg) {
				return cfg, &ConfigError{Msg: fmt.Sprintf("namespacePrefix %q is not a valid Avro namespace", cfg.NamespacePrefix)}
			}
		}
	}
	seen := map[string]bool{}
	for _, e := range cfg.Envelope {
		if e.Name == "" {
			return cfg, &ConfigError{Msg: "envelope field with empty name"}
		}
		if seen[e.Name] {
			return cfg, &ConfigError{Msg: fmt.Sprintf("envelope field %q listed twice", e.Name)}
		}
		seen[e.Name] = true
		if !json.Valid(e.Type) {
			return cfg, &ConfigError{Msg: fmt.Sprintf("envelope field %q: type is not valid JSON", e.Name)}
		}
		if _, _, err := normalizeTypeIn(e.Type, ""); err != nil {
			return cfg, &ConfigError{Msg: fmt.Sprintf("envelope field %q: invalid Avro type", e.Name), Err: err}
		}
	}
	return cfg, nil
}

// entry is a schema file or retired marker with a valid path.
type entry struct {
	path, producer, eventName string
	version                   Version // marker: Minor is unused
	retired                   bool

	// Set for parsed schema files only.
	avro      *avroSchema
	raw       []byte
	eventType string // "" if L6 failed
}

func (e *entry) dir() string { return e.producer + "/" + e.eventName }

type envelopeNorm struct {
	typeNorm string
	named    map[string]namedInfo
}

type loader struct {
	fsys          fs.FS
	cfg           Config
	entries       []*entry // in walk (lexical path) order
	violations    []Violation
	envelopeCache map[string][]envelopeNorm // namespace → normalized envelope
}

func (l *loader) add(rule, path, format string, args ...any) {
	l.violations = append(l.violations, Violation{Rule: rule, Path: path, Msg: fmt.Sprintf(format, args...)})
}

// visit classifies each path (L1, L2, L12).
func (l *loader) visit(p string, d fs.DirEntry, err error) error {
	if err != nil {
		return err
	}
	if p == "." {
		return nil
	}
	name := d.Name()
	if strings.HasPrefix(name, ".") {
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	}
	if d.IsDir() || strings.HasSuffix(name, ".md") {
		return nil
	}
	parts := strings.Split(p, "/")
	switch {
	case strings.HasSuffix(name, ".avsc"):
		l.addSchemaFile(p, parts)
	case strings.HasSuffix(name, ".retired"):
		return l.addMarker(p, parts, d)
	default:
		l.add("L12", p, "unexpected file: only .avsc schemas, .retired markers and .md files are allowed")
	}
	return nil
}

func (l *loader) addSchemaFile(p string, parts []string) {
	if len(parts) != 3 {
		l.add("L1", p, "path must be <producer>/<EventName>/<EventName>-<major>.<minor>.avsc")
		return
	}
	if !l.checkDirs(p, parts, "L1") {
		return
	}
	m := avscRE.FindStringSubmatch(parts[2])
	if m == nil {
		l.add("L1", p, "file name must be <EventName>-<major>.<minor>.avsc with no leading zeros")
		return
	}
	major, err1 := strconv.Atoi(m[2])
	minor, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil {
		l.add("L1", p, "version number too large")
		return
	}
	if m[1] != parts[1] {
		l.add("L2", p, "file EventName %q does not match directory %q", m[1], parts[1])
		return
	}
	l.entries = append(l.entries, &entry{path: p, producer: parts[0], eventName: parts[1], version: Version{major, minor}})
}

func (l *loader) addMarker(p string, parts []string, d fs.DirEntry) error {
	if len(parts) != 3 {
		l.add("L12", p, "retired marker must be <producer>/<EventName>/<EventName>-<major>.retired")
		return nil
	}
	if !l.checkDirs(p, parts, "L12") {
		return nil
	}
	m := retiredRE.FindStringSubmatch(parts[2])
	if m == nil {
		l.add("L12", p, "retired marker must be named <EventName>-<major>.retired with no leading zeros")
		return nil
	}
	major, err := strconv.Atoi(m[2])
	if err != nil {
		l.add("L12", p, "version number too large")
		return nil
	}
	if m[1] != parts[1] {
		l.add("L2", p, "marker EventName %q does not match directory %q", m[1], parts[1])
		return nil
	}
	info, err := d.Info()
	if err != nil {
		return err
	}
	if info.Size() != 0 {
		l.add("L12", p, "retired marker must be empty")
	}
	l.entries = append(l.entries, &entry{path: p, producer: parts[0], eventName: parts[1], version: Version{Major: major}, retired: true})
	return nil
}

func (l *loader) checkDirs(p string, parts []string, rule string) bool {
	if !producerRE.MatchString(parts[0]) {
		l.add(rule, p, "producer directory %q must match %s", parts[0], producerRE)
		return false
	}
	if !eventNameRE.MatchString(parts[1]) {
		l.add(rule, p, "EventName directory %q must match %s", parts[1], eventNameRE)
		return false
	}
	return true
}

// checkFiles parses each schema file and applies the per-file rules
// (L3–L7, L13, L14).
func (l *loader) checkFiles() error {
	for _, e := range l.entries {
		if e.retired {
			continue
		}
		raw, err := fs.ReadFile(l.fsys, e.path)
		if err != nil {
			return fmt.Errorf("avroschema: read %s: %w", e.path, err)
		}
		a, err := parseSchema(raw)
		if err != nil {
			l.add("L3", e.path, "%v", err)
			continue
		}
		e.avro, e.raw = a, raw
		l.checkSchema(e)
	}
	return nil
}

func (l *loader) checkSchema(e *entry) {
	info := &e.avro.info
	if info.kind != "record" {
		// Every other rule assumes a record; one clear violation is enough.
		l.add("L4", e.path, "top-level type is %q, want record", info.kind)
		return
	}
	if short := info.fullName[strings.LastIndexByte(info.fullName, '.')+1:]; short != e.eventName {
		l.add("L4", e.path, "record name %q does not match EventName %q", short, e.eventName)
	}
	l.checkNamespace(e, namespaceOf(info.fullName))

	attr := l.cfg.EventTypeAttribute
	if et, ok := info.props[attr].(string); ok && et != "" {
		e.eventType = et
	} else {
		l.add("L6", e.path, "attribute %q must be a non-empty string", attr)
	}

	l.checkEnvelope(e)
	l.checkUnions(e)
}

// checkUnions applies L13 (a union default matches the first branch) and
// L14 (no two branches decode to the same Go type).
func (l *loader) checkUnions(e *entry) {
	for _, u := range e.avro.info.unions {
		if u.defaultErr != nil {
			l.add("L13", e.path, "field %s: %v", u.path, u.defaultErr)
		}
		first := map[string]int{} // Go type → first branch with it
		for i, c := range u.classes {
			if j, dup := first[c]; dup {
				l.add("L14", e.path, "union at %s: branches %d (%s) and %d (%s) both decode to Go type %s",
					unionPath(u.path), j+1, u.branches[j], i+1, u.branches[i], c)
				continue
			}
			first[c] = i
		}
	}
}

func unionPath(p string) string {
	if p == "" {
		return "(root)"
	}
	return p
}

// checkNamespace applies L5: the namespace is <prefix>.v<major> or
// <prefix>.<segments>.v<major>; without a prefix, at least one segment must
// come before .v<major>.
func (l *loader) checkNamespace(e *entry, ns string) {
	suffix := ".v" + strconv.Itoa(e.version.Major)
	prefix := l.cfg.NamespacePrefix
	ok := strings.HasSuffix(ns, suffix) && len(ns) > len(suffix)
	if ok && prefix != "" {
		head := strings.TrimSuffix(ns, suffix)
		ok = head == prefix || strings.HasPrefix(head, prefix+".")
	}
	if ok {
		return
	}
	want := "<namespace>" + suffix
	if prefix != "" {
		want = prefix + "[.<segments>]" + suffix
	}
	l.add("L5", e.path, "namespace %q must be %s", ns, want)
}

// checkEnvelope applies L7.
func (l *loader) checkEnvelope(e *entry) {
	if len(l.cfg.Envelope) == 0 {
		return
	}
	info := &e.avro.info
	norms, err := l.envelopeNorms(namespaceOf(info.fullName))
	if err != nil {
		l.add("L7", e.path, "%v", err)
		return
	}
	for i, ef := range l.cfg.Envelope {
		f := info.field(ef.Name)
		if f == nil {
			l.add("L7", e.path, "envelope field %q is missing", ef.Name)
			continue
		}
		same := f.typeNorm == norms[i].typeNorm
		for name, def := range norms[i].named {
			if got, ok := info.namedTypes[name]; !ok || got.normalized != def.normalized {
				same = false
			}
		}
		if !same {
			l.add("L7", e.path, "envelope field %q has type %s, want %s", ef.Name, f.typeNorm, string(ef.Type))
		}
	}
}

// envelopeNorms normalizes the configured envelope types as if written in
// namespace ns (a short name like "Meta" resolves to ns.Meta). Results are
// cached per namespace.
func (l *loader) envelopeNorms(ns string) ([]envelopeNorm, error) {
	if norms, ok := l.envelopeCache[ns]; ok {
		return norms, nil
	}
	norms := make([]envelopeNorm, len(l.cfg.Envelope))
	for i, ef := range l.cfg.Envelope {
		tn, named, err := normalizeTypeIn(ef.Type, ns)
		if err != nil {
			// validateConfig checked the type; this is a failure specific to
			// the namespace, reported against the file.
			return nil, fmt.Errorf("envelope field %q: %w", ef.Name, err)
		}
		norms[i] = envelopeNorm{typeNorm: tn, named: named}
	}
	l.envelopeCache[ns] = norms
	return norms, nil
}

// checkCrossFile applies the rules that compare files (L8, L9, L10, L11).
func (l *loader) checkCrossFile() {
	byEvent, events := groupBy(l.entries, func(e *entry) string { return e.eventName })
	l.checkEventOwners(byEvent, events)
	l.checkEventTypes(byEvent, events)
	l.checkFingerprints()
	byDir, dirs := groupBy(l.entries, (*entry).dir)
	for _, d := range dirs {
		l.checkVersions(d, byDir[d])
	}
}

// groupBy groups entries by key, keeping path order within a group, and
// returns the keys sorted.
func groupBy(entries []*entry, key func(*entry) string) (map[string][]*entry, []string) {
	groups := map[string][]*entry{}
	for _, e := range entries {
		groups[key(e)] = append(groups[key(e)], e)
	}
	return groups, slices.Sorted(maps.Keys(groups))
}

// checkEventOwners applies L8: an EventName belongs to one producer (the
// alphabetically first one keeps it).
func (l *loader) checkEventOwners(byEvent map[string][]*entry, events []string) {
	for _, ev := range events {
		es := byEvent[ev]
		owner := slices.MinFunc(es, func(a, b *entry) int { return strings.Compare(a.producer, b.producer) }).producer
		for _, e := range es {
			if e.producer != owner {
				l.add("L8", e.path, "EventName %q is also defined by producer %q; EventNames must be unique across the repo", ev, owner)
			}
		}
	}
}

// checkEventTypes applies L8: all versions of an event share one eventType
// (the lowest version is the reference), and no two events share one (the
// alphabetically first EventName keeps it).
func (l *loader) checkEventTypes(byEvent map[string][]*entry, events []string) {
	owner := map[string]string{} // eventType → EventName
	for _, ev := range events {
		files := parsedByVersion(byEvent[ev])
		var ref *entry
		for _, e := range files {
			switch {
			case e.eventType == "":
				// L6 already reported it.
			case ref == nil:
				ref = e
			case e.eventType != ref.eventType:
				l.add("L8", e.path, "eventType %q differs from %q in %s; all versions of an event share one eventType", e.eventType, ref.eventType, ref.path)
			}
		}
		if ref == nil {
			continue
		}
		other, taken := owner[ref.eventType]
		if !taken {
			owner[ref.eventType] = ev
			continue
		}
		for _, e := range files {
			if e.eventType == ref.eventType {
				l.add("L8", e.path, "eventType %q is also used by EventName %q; eventTypes must be unique", ref.eventType, other)
			}
		}
	}
}

// checkFingerprints applies L9: no two files share a fingerprint (the first
// in path order keeps it).
func (l *loader) checkFingerprints() {
	seen := map[Fingerprint]string{}
	for _, e := range l.entries {
		if e.avro == nil {
			continue
		}
		fp := e.avro.fingerprint()
		if first, dup := seen[fp]; dup {
			l.add("L9", e.path, "same fingerprint %s as %s (schemas differing only in doc, aliases, defaults or logicalType share a fingerprint)", fp, first)
			continue
		}
		seen[fp] = e.path
	}
}

// parsedByVersion returns the parsed schema files of es sorted by version.
func parsedByVersion(es []*entry) []*entry {
	var out []*entry
	for _, e := range es {
		if e.avro != nil {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version.less(out[j].version) })
	return out
}

// checkVersions applies L10 (majors from 1 and contiguous, at most 2 live,
// minors from 0 and contiguous) and L11 to one EventName directory.
func (l *loader) checkVersions(dir string, es []*entry) {
	live := map[int]map[int]bool{} // major → minors
	retired := map[int]string{}    // major → marker path
	files := map[Version]*entry{}  // live schema files by version
	for _, e := range es {
		if !e.retired {
			files[e.version] = e
		}
		if e.version.Major == 0 {
			l.add("L10", e.path, "major version must be ≥ 1")
			continue
		}
		if e.retired {
			retired[e.version.Major] = e.path
			continue
		}
		if live[e.version.Major] == nil {
			live[e.version.Major] = map[int]bool{}
		}
		live[e.version.Major][e.version.Minor] = true
	}

	maxMajor := max(maxKey(live), maxKey(retired))
	for m := 1; m <= maxMajor; m++ {
		_, isLive := live[m]
		marker, isRetired := retired[m]
		switch {
		case isLive && isRetired:
			l.add("L10", marker, "major %d is retired but still has schema files", m)
		case !isLive && !isRetired:
			l.add("L10", dir, "major %d is missing: majors must be contiguous from 1 (a retired major keeps its .retired marker)", m)
		}
	}

	liveMajors := slices.Sorted(maps.Keys(live))
	if len(liveMajors) > 2 {
		l.add("L10", dir, "%d live majors %v; at most 2 are allowed: retire the oldest", len(liveMajors), liveMajors)
	}
	for _, m := range liveMajors {
		maxMinor := maxKey(live[m])
		for n := 0; n <= maxMinor; n++ {
			if !live[m][n] {
				l.add("L10", dir, "major %d: minor %d is missing: minors must be contiguous from 0", m, n)
			}
		}
		for n := 1; n <= maxMinor; n++ {
			l.checkMinor(files[Version{m, n - 1}], files[Version{m, n}])
		}
	}
}

// checkMinor applies L11: a minor passes the evolution rule against the
// previous minor. Missing or unparsable files are skipped (L3, L4 or L10
// already reported them).
func (l *loader) checkMinor(prev, next *entry) {
	if !isRecordEntry(prev) || !isRecordEntry(next) {
		return
	}
	for _, v := range appendOnly(prev.avro, next.avro, prev.eventType, next.eventType, checkCompat) {
		l.add("L11", next.path, "%s: %s (against %s)", v.Rule, v.Msg, prev.path)
	}
}

// maxKey returns the largest key of m, or 0 if m is empty.
func maxKey[V any](m map[int]V) int {
	n := 0
	for k := range m {
		n = max(n, k)
	}
	return n
}

// isRecordEntry reports whether e is a parsed record schema file.
func isRecordEntry(e *entry) bool {
	return e != nil && e.avro != nil && e.avro.info.kind == "record"
}

func (l *loader) buildSet() *Set {
	s := &Set{byFP: map[Fingerprint]*Schema{}, byVersion: map[string]map[Version]*Schema{}}
	for _, e := range l.entries {
		if e.retired {
			continue
		}
		sc := &Schema{
			Producer:    e.producer,
			EventName:   e.eventName,
			EventType:   e.eventType,
			Version:     e.version,
			Path:        e.path,
			Fingerprint: e.avro.fingerprint(),
			Canonical:   e.avro.canonical(),
			Raw:         e.raw,
			avro:        e.avro,
		}
		s.all = append(s.all, sc)
		s.byFP[sc.Fingerprint] = sc
		if s.byVersion[sc.EventName] == nil {
			s.byVersion[sc.EventName] = map[Version]*Schema{}
		}
		s.byVersion[sc.EventName][sc.Version] = sc
	}
	sort.Slice(s.all, func(i, j int) bool { return s.all[i].Path < s.all[j].Path })
	return s
}

// sortViolations orders by path, then rule number, then message.
func sortViolations(vs []Violation) {
	sort.SliceStable(vs, func(i, j int) bool {
		a, b := vs[i], vs[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if ra, rb := ruleOrder(a.Rule), ruleOrder(b.Rule); ra != rb {
			return ra < rb
		}
		return a.Msg < b.Msg
	})
}

// ruleOrder sorts "L2" before "L10" (by prefix letter, then number).
func ruleOrder(rule string) int {
	if len(rule) < 2 {
		return 0
	}
	n, err := strconv.Atoi(rule[1:])
	if err != nil {
		return int(rule[0]) * 1000
	}
	return int(rule[0])*1000 + n
}
