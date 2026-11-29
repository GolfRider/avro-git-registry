package avroschema

// This is the ONLY file that imports the Avro library (DESIGN.md Section 4).
// Every other file uses the unexported wrapper below, so replacing the
// library means changing this file only. No avro.* type leaves this file.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/twmb/avro"
)

// avroSchema is a parsed schema handle plus the plain-data summary that the
// load and compat rules need. It is immutable after parseSchema returns.
type avroSchema struct {
	s     *avro.Schema
	fp    Fingerprint
	info  schemaInfo
	shape *shape // value structure, for the encoder's unknown-key check
}

// schemaInfo is plain data derived from the library's schema tree.
// It holds no library types.
type schemaInfo struct {
	kind       string               // top-level Avro type ("record" for valid event schemas)
	fullName   string               // top-level record full name; "" if not a named type
	props      map[string]any       // top-level custom attributes (e.g. eventType)
	fields     []fieldInfo          // top-level record fields, in order
	namedTypes map[string]namedInfo // every named type defined in the schema, by full name
	unions     []unionInfo          // every union anywhere in the schema, in walk order
}

// field returns the top-level field with the given name, or nil.
func (i *schemaInfo) field(name string) *fieldInfo {
	for j := range i.fields {
		if i.fields[j].name == name {
			return &i.fields[j]
		}
	}
	return nil
}

// fieldInfo describes one top-level record field.
type fieldInfo struct {
	name       string
	hasDefault bool
	normalized string // whole field (DESIGN.md Section 6 normalization)
	typeNorm   string // field type only, same normalization
}

// namedInfo describes one named type (record, enum or fixed).
type namedInfo struct {
	kind       string   // "record", "enum" or "fixed"
	fieldNames []string // record field names, in order (records only)
	normalized string   // the definition, normalized
}

// unionInfo describes one union and, if it is a field type with a default,
// whether that default is valid for the first branch (L13).
type unionInfo struct {
	path       string   // location, e.g. "addr.kind" or "tags[]"
	branches   []string // short display name per branch
	classes    []string // decoded Go type per branch (L14)
	defaultErr error    // non-nil if the field default is invalid for branch 0
}

// parseSchema parses an Avro schema (JSON) and builds its summary. The
// library validates names, types and defaults; its errors are untyped, so
// they are wrapped as-is.
func parseSchema(raw []byte) (*avroSchema, error) {
	s, err := avro.Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("parse avro schema: %w", err)
	}
	info, sh, err := inspect(s)
	if err != nil {
		return nil, err
	}
	return &avroSchema{s: s, fp: rabinFingerprint(s.Canonical()), info: info, shape: sh}, nil
}

// canonical returns the schema's Parsing Canonical Form.
func (a *avroSchema) canonical() []byte { return a.s.Canonical() }

// fingerprint returns the CRC-64-AVRO fingerprint of the canonical form.
func (a *avroSchema) fingerprint() Fingerprint { return a.fp }

// rabinFingerprint computes CRC-64-AVRO over b as a number. It uses Sum64,
// never Sum: Sum returns big-endian bytes, which must not reach the wire.
func rabinFingerprint(b []byte) Fingerprint {
	h := avro.NewRabin()
	h.Write(b) // hash.Hash.Write never returns an error
	return Fingerprint(h.Sum64())
}

// checkCompat reports whether data written with writer can be read with
// reader. The library's argument order is (writer, reader); hamba/avro uses
// the opposite, so the parameter names here are the contract.
func checkCompat(writer, reader *avroSchema) error {
	return avro.CheckCompatibility(writer.s, reader.s)
}

// appendEncode appends the Avro binary encoding of v to dst. A library
// panic (for an unusual Go value) becomes an error.
func (a *avroSchema) appendEncode(dst []byte, v any) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("avro encode: library panic: %v", r)
		}
	}()
	return a.s.AppendEncode(dst, v)
}

// decode decodes one value from body and returns it with the unread rest.
// The library bounds every length by the input (verified in Phase 0); a
// panic would still become an error, so input bytes can never crash us.
func (a *avroSchema) decode(body []byte) (out map[string]any, rest []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, rest, err = nil, nil, fmt.Errorf("avro decode: library panic: %v", r)
		}
	}()
	rest, err = a.s.Decode(body, &out)
	if err != nil {
		return nil, nil, err
	}
	return out, rest, nil
}

// decodeAvroJSON parses a value in Avro's standard JSON encoding (tagged
// unions, bytes as code-point strings) into the native Go value with bare
// union values, as the Decoder returns them. The library keeps union tags
// in the Go value when reading tagged JSON, so the value takes one trip
// through the binary form to drop them. Used by the cross-language vectors.
func (a *avroSchema) decodeAvroJSON(b []byte) (map[string]any, error) {
	var tagged any
	if err := a.s.DecodeJSON(b, &tagged, avro.TaggedUnions()); err != nil {
		return nil, err
	}
	body, err := a.s.AppendEncode(nil, tagged, avro.TaggedUnions())
	if err != nil {
		return nil, err
	}
	v, rest, err := a.decode(body)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("avro JSON: %d trailing bytes after re-encoding", len(rest))
	}
	return v, nil
}

// encodeAvroJSON renders a native value in Avro's standard JSON encoding.
func (a *avroSchema) encodeAvroJSON(v any) ([]byte, error) {
	return a.s.EncodeJSON(v, avro.TaggedUnions())
}

// normalizeTypeIn normalizes a standalone Avro type (JSON), interpreted as if
// it were written inside namespace ns. It returns the normalized type and
// the named types it defines. Used for envelope fields (L7).
func normalizeTypeIn(rawType []byte, ns string) (string, map[string]namedInfo, error) {
	nsAttr := ""
	if ns != "" {
		b, _ := json.Marshal(ns)
		nsAttr = `,"namespace":` + string(b)
	}
	probe := `{"type":"record","name":"AvroschemaEnvelopeProbe"` + nsAttr +
		`,"fields":[{"name":"f","type":` + string(rawType) + `}]}`
	a, err := parseSchema([]byte(probe))
	if err != nil {
		return "", nil, err
	}
	named := make(map[string]namedInfo, len(a.info.namedTypes))
	for k, v := range a.info.namedTypes {
		if k != a.info.fullName {
			named[k] = v
		}
	}
	return a.info.fields[0].typeNorm, named, nil
}

// ---------------------------------------------------------------------------
// Inspection: walk the library's schema tree once and build schemaInfo.

// inspect builds schemaInfo. The library's Root() contains a panic for a
// case that should be unreachable after a successful parse; recover turns it
// into an error so library code never panics.
func inspect(s *avro.Schema) (info schemaInfo, sh *shape, err error) {
	defer func() {
		if r := recover(); r != nil {
			info, sh, err = schemaInfo{}, nil, fmt.Errorf("inspect avro schema: library panic: %v", r)
		}
	}()
	root := s.Root()
	w := &walker{named: map[string]*namedEntry{}}
	if _, _, err := w.norm(root, "", ""); err != nil {
		return schemaInfo{}, nil, err
	}
	info = schemaInfo{
		kind:       root.Type,
		props:      root.Props,
		namedTypes: make(map[string]namedInfo, len(w.named)),
		unions:     w.unions,
	}
	for name, e := range w.named {
		info.namedTypes[name] = namedInfo{kind: e.kind, fieldNames: e.fieldNames, normalized: e.normalized}
	}
	if root.Type == "record" {
		info.fullName = fullName(root.Name, root.Namespace)
		info.fields = w.topFields
	}
	sh, err = buildShape(root, "", map[string]*shape{})
	if err != nil {
		return schemaInfo{}, nil, err
	}
	return info, sh, nil
}

// namedEntry is a named type seen during the walk. class is known on entry
// (so recursive references resolve); normalized is filled when complete.
type namedEntry struct {
	kind       string
	class      string
	fieldNames []string
	normalized string
}

type walker struct {
	named     map[string]*namedEntry
	unions    []unionInfo
	topFields []fieldInfo
	depth     int // record nesting depth; 1 = top-level record
}

// Go type names of decoded values, as reported by reflect (fmt %T). Tests
// assert these against what the library actually decodes.
const (
	classNil      = "<nil>"
	classBool     = "bool"
	classInt32    = "int32"
	classInt64    = "int64"
	classFloat32  = "float32"
	classFloat64  = "float64"
	classBytes    = "[]uint8"
	classString   = "string"
	classArray    = "[]interface {}"
	classMap      = "map[string]interface {}"
	classRat      = "*big.Rat"
	classTime     = "time.Time"
	classDuration = "time.Duration"
	classAvroDur  = "avro.Duration"
	classUUIDFix  = "[16]uint8"
)

func primitiveClass(t string) (string, bool) {
	switch t {
	case "null":
		return classNil, true
	case "boolean":
		return classBool, true
	case "int":
		return classInt32, true
	case "long":
		return classInt64, true
	case "float":
		return classFloat32, true
	case "double":
		return classFloat64, true
	case "bytes":
		return classBytes, true
	case "string":
		return classString, true
	}
	return "", false
}

// logicalClass returns the decoded Go type for a logical type on its base
// type, or base if the logical type does not apply (Avro ignores a logical
// type on the wrong base type).
func logicalClass(base, typ, logical string, size int) string {
	switch logical {
	case "decimal", "big-decimal":
		if typ == "bytes" || typ == "fixed" {
			return classRat
		}
	case "uuid":
		if typ == "string" {
			return classString
		}
		if typ == "fixed" && size == 16 {
			return classUUIDFix
		}
	case "date":
		if typ == "int" {
			return classTime
		}
	case "time-millis":
		if typ == "int" {
			return classDuration
		}
	case "time-micros":
		if typ == "long" {
			return classDuration
		}
	case "timestamp-millis", "timestamp-micros", "timestamp-nanos",
		"local-timestamp-millis", "local-timestamp-micros", "local-timestamp-nanos":
		if typ == "long" {
			return classTime
		}
	case "duration":
		if typ == "fixed" && size == 12 {
			return classAvroDur
		}
	}
	return base
}

// norm returns the normalized form of node n (as a JSON-ready value), its
// decoded Go class, and records named types and unions on the way.
// ns is the enclosing namespace used to resolve name references.
// Named types normalize to their full name; their definitions are stored in
// w.named (compared separately by C4).
func (w *walker) norm(n *avro.SchemaNode, ns, path string) (any, string, error) {
	if base, ok := primitiveClass(n.Type); ok {
		class := logicalClass(base, n.Type, n.LogicalType, 0)
		obj := map[string]any{"type": n.Type}
		addLogical(obj, n)
		addProps(obj, n.Props)
		if len(obj) == 1 {
			return n.Type, class, nil
		}
		return obj, class, nil
	}

	switch n.Type {
	case "record", "error":
		return w.record(n, path)
	case "enum":
		full := fullName(n.Name, n.Namespace)
		if err := w.define(full, "enum", classString); err != nil {
			return nil, "", err
		}
		obj := map[string]any{"type": "enum", "name": full, "symbols": n.Symbols}
		if n.HasEnumDefault {
			obj["default"] = n.EnumDefault
		}
		addAliases(obj, n.Aliases, namespaceOf(full))
		addProps(obj, n.Props)
		return full, classString, w.finish(full, obj)
	case "fixed":
		full := fullName(n.Name, n.Namespace)
		class := logicalClass(classBytes, "fixed", n.LogicalType, n.Size)
		if err := w.define(full, "fixed", class); err != nil {
			return nil, "", err
		}
		obj := map[string]any{"type": "fixed", "name": full, "size": n.Size}
		addLogical(obj, n)
		addAliases(obj, n.Aliases, namespaceOf(full))
		addProps(obj, n.Props)
		return full, class, w.finish(full, obj)
	case "array":
		if n.Items == nil {
			return nil, "", errors.New("array without items")
		}
		items, _, err := w.norm(n.Items, ns, path+"[]")
		if err != nil {
			return nil, "", err
		}
		obj := map[string]any{"type": "array", "items": items}
		addProps(obj, n.Props)
		return obj, classArray, nil
	case "map":
		if n.Values == nil {
			return nil, "", errors.New("map without values")
		}
		values, _, err := w.norm(n.Values, ns, path+"{}")
		if err != nil {
			return nil, "", err
		}
		obj := map[string]any{"type": "map", "values": values}
		addProps(obj, n.Props)
		return obj, classMap, nil
	case "union":
		u := unionInfo{path: path}
		branches := make([]any, len(n.Branches))
		for i := range n.Branches {
			b, class, err := w.norm(&n.Branches[i], ns, path)
			if err != nil {
				return nil, "", err
			}
			branches[i] = b
			u.branches = append(u.branches, displayName(b))
			u.classes = append(u.classes, class)
		}
		w.unions = append(w.unions, u)
		return branches, "union", nil
	}

	// Otherwise n is a reference to a named type defined earlier.
	full := resolveRef(n.Type, ns)
	e, ok := w.named[full]
	if !ok {
		return nil, "", fmt.Errorf("unresolved type reference %q (resolved as %q)", n.Type, full)
	}
	return full, e.class, nil
}

func (w *walker) record(n *avro.SchemaNode, path string) (any, string, error) {
	full := fullName(n.Name, n.Namespace)
	if err := w.define(full, "record", classMap); err != nil {
		return nil, "", err
	}
	w.depth++
	defer func() { w.depth-- }()
	childNS := namespaceOf(full)
	fields := make([]any, 0, len(n.Fields))
	names := make([]string, 0, len(n.Fields))
	for i := range n.Fields {
		f := &n.Fields[i]
		t, _, err := w.norm(&f.Type, childNS, joinPath(path, f.Name))
		if err != nil {
			return nil, "", err
		}
		if f.HasDefault && f.Type.Type == "union" && len(f.Type.Branches) > 0 {
			// norm appends a union after walking its branches (which may
			// append nested unions), so the field's own union is the last.
			w.unions[len(w.unions)-1].defaultErr = checkFirstBranchDefault(f.Type.Branches[0], f.Default)
		}
		fobj := map[string]any{"name": f.Name, "type": t}
		if f.HasDefault {
			fobj["default"] = jsonSafe(f.Default)
		}
		if f.Order != "" {
			fobj["order"] = f.Order
		}
		if len(f.Aliases) > 0 {
			fobj["aliases"] = f.Aliases
		}
		addProps(fobj, f.Props)
		fields = append(fields, fobj)
		names = append(names, f.Name)
		if w.depth == 1 {
			fn, err := marshalNorm(fobj)
			if err != nil {
				return nil, "", err
			}
			tn, err := marshalNorm(t)
			if err != nil {
				return nil, "", err
			}
			w.topFields = append(w.topFields, fieldInfo{name: f.Name, hasDefault: f.HasDefault, normalized: fn, typeNorm: tn})
		}
	}
	w.named[full].fieldNames = names
	obj := map[string]any{"type": "record", "name": full, "fields": fields}
	addAliases(obj, n.Aliases, childNS)
	addProps(obj, n.Props)
	return full, classMap, w.finish(full, obj)
}

func (w *walker) define(full, kind, class string) error {
	if _, dup := w.named[full]; dup {
		return fmt.Errorf("named type %q defined twice", full)
	}
	w.named[full] = &namedEntry{kind: kind, class: class}
	return nil
}

func (w *walker) finish(full string, obj map[string]any) error {
	s, err := marshalNorm(obj)
	if err != nil {
		return err
	}
	w.named[full].normalized = s
	return nil
}

func addLogical(obj map[string]any, n *avro.SchemaNode) {
	if n.LogicalType == "" {
		return
	}
	obj["logicalType"] = n.LogicalType
	if n.LogicalType == "decimal" || n.LogicalType == "big-decimal" {
		obj["precision"] = n.Precision
		obj["scale"] = n.Scale
	}
}

func addProps(obj map[string]any, props map[string]any) {
	for k, v := range props {
		if _, reserved := obj[k]; !reserved {
			obj[k] = jsonSafe(v)
		}
	}
}

func addAliases(obj map[string]any, aliases []string, ns string) {
	if len(aliases) == 0 {
		return
	}
	out := make([]string, len(aliases))
	for i, a := range aliases {
		out[i] = resolveRef(a, ns)
	}
	sort.Strings(out)
	obj["aliases"] = out
}

// marshalNorm renders a normalized value as JSON. encoding/json sorts map
// keys, so the output is deterministic.
func marshalNorm(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("normalize schema: %w", err)
	}
	return string(b), nil
}

// jsonSafe makes a default or property value marshalable without losing
// exactness: integers stay integers, and non-finite floats (which JSON
// cannot hold) become tagged strings.
func jsonSafe(v any) any {
	switch x := v.(type) {
	case float32:
		return jsonSafe(float64(x))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "avroschema:float:" + strconv.FormatFloat(x, 'g', -1, 64)
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = jsonSafe(x[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = jsonSafe(e)
		}
		return out
	}
	return v
}

// fullName returns the full name of a named type definition.
func fullName(name, ns string) string {
	if strings.Contains(name, ".") || ns == "" {
		return name
	}
	return ns + "." + name
}

// namespaceOf returns the namespace part of a full name.
func namespaceOf(full string) string {
	if i := strings.LastIndexByte(full, '.'); i >= 0 {
		return full[:i]
	}
	return ""
}

// resolveRef resolves a name reference against the enclosing namespace
// (Avro rule: a name without a dot takes the enclosing namespace).
func resolveRef(name, ns string) string { return fullName(name, ns) }

// displayName returns a short label for a normalized branch, for messages.
func displayName(b any) string {
	switch x := b.(type) {
	case string:
		return x
	case map[string]any:
		t, _ := x["type"].(string)
		if lt, ok := x["logicalType"].(string); ok {
			return t + "(" + lt + ")"
		}
		return t
	}
	return fmt.Sprint(b)
}

// ---------------------------------------------------------------------------
// L13: a union default must be valid for the union's first branch.

// checkFirstBranchDefault reports whether def (the library's typed default)
// is a valid default for branch alone. It asks the library itself: it parses
// a probe record whose only field has the branch's type and this default.
func checkFirstBranchDefault(branch avro.SchemaNode, def any) error {
	bs, err := branch.Schema()
	if err != nil {
		return fmt.Errorf("first branch: %w", err)
	}
	dj, err := defaultJSON(def)
	if err != nil {
		return err
	}
	probe := `{"type":"record","name":"AvroschemaDefaultProbe","fields":[{"name":"f","type":` +
		bs.String() + `,"default":` + dj + `}]}`
	if _, err := avro.Parse(probe); err != nil {
		return fmt.Errorf("default %s is not valid for the first branch %s: %w", dj, truncate(bs.String(), 60), err)
	}
	return nil
}

// truncate shortens s to at most n bytes for error messages.
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// defaultJSON renders a typed default back into Avro's JSON default form.
// bytes and fixed defaults are strings with one code point per byte.
func defaultJSON(v any) (string, error) {
	b, err := appendDefaultJSON(nil, v)
	return string(b), err
}

func appendDefaultJSON(b []byte, v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, x), nil
	case int32:
		return strconv.AppendInt(b, int64(x), 10), nil
	case int64:
		return strconv.AppendInt(b, x, 10), nil
	case int:
		return strconv.AppendInt(b, int64(x), 10), nil
	case float32:
		return appendFloatJSON(b, float64(x), 32), nil
	case float64:
		return appendFloatJSON(b, x, 64), nil
	case string:
		s, _ := json.Marshal(x)
		return append(b, s...), nil
	case []byte:
		r := make([]rune, len(x))
		for i, c := range x {
			r[i] = rune(c)
		}
		s, _ := json.Marshal(string(r))
		return append(b, s...), nil
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = appendDefaultJSON(b, e); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b = append(b, '{')
		for i, k := range keys {
			if i > 0 {
				b = append(b, ',')
			}
			ks, _ := json.Marshal(k)
			b = append(append(b, ks...), ':')
			var err error
			if b, err = appendDefaultJSON(b, x[k]); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	}
	return nil, fmt.Errorf("unsupported default value type %T", v)
}

func appendFloatJSON(b []byte, f float64, bits int) []byte {
	switch {
	case math.IsNaN(f):
		return append(b, `"NaN"`...)
	case math.IsInf(f, 1):
		return append(b, `"Infinity"`...)
	case math.IsInf(f, -1):
		return append(b, `"-Infinity"`...)
	}
	return strconv.AppendFloat(b, f, 'g', -1, bits)
}

// ---------------------------------------------------------------------------
// Value shape: the parts of a schema that can hold map or slice values, so
// the encoder can reject map keys that are not record fields.

// shape is a node of the value structure. Named records are shared by
// pointer, so recursive schemas are fine (values are finite).
type shape struct {
	kind     string            // "record", "map", "array", "union" or "leaf"
	name     string            // record full name
	fields   map[string]*shape // record fields by name
	order    []string          // record field names in schema order
	elem     *shape            // array items or map values
	branches []*shape          // union branches
	deep     bool              // this shape can contain a record
}

var leafShape = &shape{kind: "leaf"}

func buildShape(n *avro.SchemaNode, ns string, named map[string]*shape) (*shape, error) {
	if _, ok := primitiveClass(n.Type); ok {
		return leafShape, nil
	}
	switch n.Type {
	case "record", "error":
		full := fullName(n.Name, n.Namespace)
		sh := &shape{kind: "record", name: full, fields: make(map[string]*shape, len(n.Fields)), deep: true}
		named[full] = sh
		for i := range n.Fields {
			f, err := buildShape(&n.Fields[i].Type, namespaceOf(full), named)
			if err != nil {
				return nil, err
			}
			sh.fields[n.Fields[i].Name] = f
			sh.order = append(sh.order, n.Fields[i].Name)
		}
		return sh, nil
	case "enum", "fixed":
		named[fullName(n.Name, n.Namespace)] = leafShape
		return leafShape, nil
	case "array", "map":
		child := n.Items
		if n.Type == "map" {
			child = n.Values
		}
		if child == nil {
			return nil, fmt.Errorf("%s without element type", n.Type)
		}
		e, err := buildShape(child, ns, named)
		if err != nil {
			return nil, err
		}
		return &shape{kind: n.Type, elem: e, deep: e.deep}, nil
	case "union":
		sh := &shape{kind: "union"}
		for i := range n.Branches {
			b, err := buildShape(&n.Branches[i], ns, named)
			if err != nil {
				return nil, err
			}
			sh.branches = append(sh.branches, b)
			sh.deep = sh.deep || b.deep
		}
		return sh, nil
	}
	full := resolveRef(n.Type, ns)
	sh, ok := named[full]
	if !ok {
		return nil, fmt.Errorf("unresolved type reference %q", n.Type)
	}
	return sh, nil
}

// checkKeys reports map keys in v that are not fields of the record they
// are given for, at any depth. Only map[string]any and []any values are
// inspected (other Go values cannot carry stray keys the library would
// silently drop).
func (a *avroSchema) checkKeys(v any) error {
	if !hasUnknownKeys(v, a.shape) {
		return nil // fast path: no allocations
	}
	return checkKeys(v, a.shape, "") // slow path: build a precise message
}

// hasUnknownKeys is the allocation-free form of checkKeys: it only answers
// whether any stray key exists.
func hasUnknownKeys(v any, sh *shape) bool {
	if !sh.deep {
		return false
	}
	switch sh.kind {
	case "record":
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for k, fv := range m {
			f, ok := sh.fields[k]
			if !ok || hasUnknownKeys(fv, f) {
				return true
			}
		}
	case "map":
		if m, ok := v.(map[string]any); ok {
			for _, e := range m {
				if hasUnknownKeys(e, sh.elem) {
					return true
				}
			}
		}
	case "array":
		if s, ok := v.([]any); ok {
			for _, e := range s {
				if hasUnknownKeys(e, sh.elem) {
					return true
				}
			}
		}
	case "union":
		if b := unionBranch(v, sh); b != nil {
			return hasUnknownKeys(v, b)
		}
	}
	return false
}

// unionBranch returns the branch of union sh that takes v, or nil if v is
// not a map or slice (other values cannot carry stray keys). L14 makes the
// branch unique: at most one branch takes a map (record or map) and at most
// one takes a slice.
func unionBranch(v any, sh *shape) *shape {
	var takes func(kind string) bool
	switch v.(type) {
	case map[string]any:
		takes = func(kind string) bool { return kind == "record" || kind == "map" }
	case []any:
		takes = func(kind string) bool { return kind == "array" }
	default:
		return nil
	}
	for _, b := range sh.branches {
		if takes(b.kind) {
			return b
		}
	}
	return nil
}

// checkKeys is the slow path: it names the first stray keys it finds, in a
// deterministic order.
func checkKeys(v any, sh *shape, path string) error {
	if !sh.deep {
		return nil // nothing below can hold a record
	}
	switch sh.kind {
	case "record":
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		var unknown []string
		for k := range m {
			if _, ok := sh.fields[k]; !ok {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			where := sh.name
			if path != "" {
				where = path + " (" + sh.name + ")"
			}
			return fmt.Errorf("%s in record %s", quoteAll(unknown), where)
		}
		for _, name := range sh.order { // schema order: deterministic
			if fv, ok := m[name]; ok {
				if err := checkKeys(fv, sh.fields[name], joinPath(path, name)); err != nil {
					return err
				}
			}
		}
	case "map":
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		keys := make([]string, 0, len(m)) // sorted: deterministic errors
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := checkKeys(m[k], sh.elem, path+"["+strconv.Quote(k)+"]"); err != nil {
				return err
			}
		}
	case "array":
		s, ok := v.([]any)
		if !ok {
			return nil
		}
		for i, e := range s {
			if err := checkKeys(e, sh.elem, path+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	case "union":
		if b := unionBranch(v, sh); b != nil {
			return checkKeys(v, b, path)
		}
	}
	return nil
}

func joinPath(path, field string) string {
	if path == "" {
		return field
	}
	return path + "." + field
}

func quoteAll(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = strconv.Quote(s)
	}
	return strings.Join(q, ", ")
}
