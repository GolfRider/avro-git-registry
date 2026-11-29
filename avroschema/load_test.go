package avroschema

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// sch builds a schema file body. fields is the JSON array of fields.
func sch(name, ns, eventType, fields string) []byte {
	et := ""
	if eventType != "" {
		et = fmt.Sprintf(`"eventType":%q,`, eventType)
	}
	return []byte(fmt.Sprintf(`{"type":"record","name":%q,"namespace":%q,%s"fields":%s}`, name, ns, et, fields))
}

const (
	f0 = `[{"name":"id","type":"string"}]`
	f1 = `[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null}]`
	f2 = `[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null},{"name":"n","type":"int","default":0}]`
)

func file(b []byte) *fstest.MapFile { return &fstest.MapFile{Data: b} }

// validTree is a small repo that passes every rule.
func validTree() fstest.MapFS {
	return fstest.MapFS{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc":   file(sch("OrderPlaced", "com.ex.orders.v1", "ORDER.PLACED", f0)),
		"orders/OrderPlaced/OrderPlaced-1.1.avsc":   file(sch("OrderPlaced", "com.ex.orders.v1", "ORDER.PLACED", f1)),
		"orders/OrderPlaced/OrderPlaced-2.0.avsc":   file(sch("OrderPlaced", "com.ex.orders.v2", "ORDER.PLACED", `[{"name":"id","type":"long"}]`)),
		"orders/OrderShipped/OrderShipped-1.0.avsc": file(sch("OrderShipped", "com.ex.orders.v1", "ORDER.SHIPPED", f0)),
		"orders/README.md":                          file([]byte("# docs are ignored")),
		".git/config":                               file([]byte("hidden dirs are ignored")),
		"orders/.DS_Store":                          file([]byte("hidden files are ignored")),
	}
}

// violations runs Load and returns the violations (failing the test if
// Load returned some other error).
func violations(t *testing.T, fsys fs.FS, cfg Config) []Violation {
	t.Helper()
	_, err := Load(fsys, cfg)
	if err == nil {
		return nil
	}
	var le *LoadError
	if !errors.As(err, &le) {
		t.Fatalf("Load error is %T (%v), want *LoadError", err, err)
	}
	return le.Violations
}

// wantRule asserts exactly one violation exists for rule at path, with msg
// containing substr.
func wantRule(t *testing.T, vs []Violation, rule, path, substr string) {
	t.Helper()
	n := 0
	for _, v := range vs {
		if v.Rule == rule && v.Path == path && strings.Contains(v.Msg, substr) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want 1 violation %s %s %q, got %d; all violations:\n%s", rule, path, substr, n, dump(vs))
	}
}

func wantOnly(t *testing.T, vs []Violation, rules ...string) {
	t.Helper()
	allowed := map[string]bool{}
	for _, r := range rules {
		allowed[r] = true
	}
	for _, v := range vs {
		if !allowed[v.Rule] {
			t.Errorf("unexpected violation: %s", v)
		}
	}
}

func dump(vs []Violation) string {
	var b strings.Builder
	for _, v := range vs {
		b.WriteString("  " + v.String() + "\n")
	}
	return b.String()
}

func TestLoadValid(t *testing.T) {
	set, err := Load(validTree(), Config{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	all := set.All()
	var paths []string
	for _, s := range all {
		paths = append(paths, s.Path)
	}
	want := "orders/OrderPlaced/OrderPlaced-1.0.avsc,orders/OrderPlaced/OrderPlaced-1.1.avsc,orders/OrderPlaced/OrderPlaced-2.0.avsc,orders/OrderShipped/OrderShipped-1.0.avsc"
	if strings.Join(paths, ",") != want {
		t.Fatalf("All() = %v", paths)
	}
	s, ok := set.Get("OrderPlaced", Version{1, 1})
	if !ok {
		t.Fatal("Get OrderPlaced 1.1 not found")
	}
	if s.Producer != "orders" || s.EventName != "OrderPlaced" || s.EventType != "ORDER.PLACED" || s.Version != (Version{1, 1}) {
		t.Errorf("schema = %+v", s)
	}
	if len(s.Canonical) == 0 || len(s.Raw) == 0 || s.Fingerprint == 0 {
		t.Error("Canonical/Raw/Fingerprint not set")
	}
	if got, ok := set.ByFingerprint(s.Fingerprint); !ok || got != s {
		t.Error("ByFingerprint does not return the same schema")
	}
	if _, ok := set.ByFingerprint(0); ok {
		t.Error("ByFingerprint(0) found something")
	}
	if _, ok := set.Get("OrderPlaced", Version{3, 0}); ok {
		t.Error("Get unknown version found something")
	}
	// All returns a fresh slice: callers cannot reorder the set.
	all[0], all[1] = all[1], all[0]
	if set.All()[0].Path != "orders/OrderPlaced/OrderPlaced-1.0.avsc" {
		t.Error("All() exposes internal slice")
	}
}

func TestLoadEmpty(t *testing.T) {
	set, err := Load(fstest.MapFS{}, Config{})
	if err != nil || len(set.All()) != 0 {
		t.Fatalf("empty root: set=%v err=%v", set, err)
	}
}

func TestVersionString(t *testing.T) {
	if got := (Version{2, 13}).String(); got != "2.13" {
		t.Errorf("Version.String() = %q", got)
	}
}

func TestL1Path(t *testing.T) {
	good := sch("OrderPlaced", "com.ex.v1", "E", f0)
	tests := []struct{ path, substr string }{
		{"OrderPlaced-1.0.avsc", "path must be"},
		{"orders/OrderPlaced-1.0.avsc", "path must be"},
		{"orders/OrderPlaced/extra/OrderPlaced-1.0.avsc", "path must be"},
		{"Orders/OrderPlaced/OrderPlaced-1.0.avsc", "producer"},
		{"-orders/OrderPlaced/OrderPlaced-1.0.avsc", "producer"},
		{"orders/orderPlaced/orderPlaced-1.0.avsc", "EventName"},
		{"orders/Order_Placed/Order_Placed-1.0.avsc", "EventName"},
		{"orders/OrderPlaced/OrderPlaced-01.0.avsc", "file name"},
		{"orders/OrderPlaced/OrderPlaced-1.00.avsc", "file name"},
		{"orders/OrderPlaced/OrderPlaced-1.avsc", "file name"},
		{"orders/OrderPlaced/OrderPlaced_1.0.avsc", "file name"},
		{"orders/OrderPlaced/OrderPlaced-99999999999999999999.0.avsc", "too large"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{tt.path: file(good)}, Config{})
			wantRule(t, vs, "L1", tt.path, tt.substr)
			wantOnly(t, vs, "L1")
		})
	}
}

func TestL2DirectoryMatchesFile(t *testing.T) {
	p := "orders/OrderPlaced/OrderShipped-1.0.avsc"
	vs := violations(t, fstest.MapFS{p: file(sch("OrderShipped", "com.ex.v1", "E", f0))}, Config{})
	wantRule(t, vs, "L2", p, "directory")
	wantOnly(t, vs, "L2")
}

func TestL3Parse(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	for name, body := range map[string]string{
		"not json":     `{`,
		"unknown type": `{"type":"record","name":"OrderPlaced","namespace":"a.v1","eventType":"E","fields":[{"name":"a","type":"nope"}]}`,
		"bad default":  `{"type":"record","name":"OrderPlaced","namespace":"a.v1","eventType":"E","fields":[{"name":"a","type":"int","default":"x"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{p: file([]byte(body))}, Config{})
			wantRule(t, vs, "L3", p, "parse")
			wantOnly(t, vs, "L3")
		})
	}
}

func TestL4RecordAndName(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	vs := violations(t, fstest.MapFS{p: file([]byte(`"string"`))}, Config{})
	wantRule(t, vs, "L4", p, "record")
	wantOnly(t, vs, "L4")

	vs = violations(t, fstest.MapFS{p: file(sch("Other", "com.ex.v1", "E", f0))}, Config{})
	wantRule(t, vs, "L4", p, `"Other"`)
	wantOnly(t, vs, "L4")

	// A dotted name carries its own namespace; the short name must match.
	vs = violations(t, fstest.MapFS{p: file([]byte(`{"type":"record","name":"com.ex.v1.OrderPlaced","eventType":"E","fields":[]}`))}, Config{})
	wantOnly(t, vs)
}

func TestL5Namespace(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	tests := []struct {
		ns, prefix string
		ok         bool
	}{
		{"com.ex.v1", "", true},
		{"a.v1", "", true},
		{"v1", "", false},
		{"", "", false},
		{"com.ex.v2", "", false},
		{"com.ex.v10", "", false},
		{"com.ex.version1", "", false},
		{"com.ex.v1", "com.ex", true},
		{"com.ex.orders.v1", "com.ex", true},
		{"com.ex.v1", "com.ex.v1", false},
		{"com.examplefoo.v1", "com.ex", false},
		{"org.ex.v1", "com.ex", false},
	}
	for _, tt := range tests {
		t.Run(tt.ns+"/"+tt.prefix, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{p: file(sch("OrderPlaced", tt.ns, "E", f0))}, Config{NamespacePrefix: tt.prefix})
			if tt.ok {
				wantOnly(t, vs)
			} else {
				wantRule(t, vs, "L5", p, "namespace")
				wantOnly(t, vs, "L5")
			}
		})
	}
}

func TestL6EventType(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	for name, body := range map[string]string{
		"missing":    string(sch("OrderPlaced", "a.v1", "", f0)),
		"empty":      `{"type":"record","name":"OrderPlaced","namespace":"a.v1","eventType":"","fields":[]}`,
		"not string": `{"type":"record","name":"OrderPlaced","namespace":"a.v1","eventType":5,"fields":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{p: file([]byte(body))}, Config{})
			wantRule(t, vs, "L6", p, "eventType")
			wantOnly(t, vs, "L6")
		})
	}
	// Custom attribute name.
	body := `{"type":"record","name":"OrderPlaced","namespace":"a.v1","kind":"X","fields":[]}`
	vs := violations(t, fstest.MapFS{p: file([]byte(body))}, Config{EventTypeAttribute: "kind"})
	wantOnly(t, vs)
	vs = violations(t, fstest.MapFS{p: file([]byte(body))}, Config{})
	wantRule(t, vs, "L6", p, "eventType")
}

func TestL7Envelope(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	cfg := Config{Envelope: []EnvelopeField{
		{Name: "id", Type: json.RawMessage(`"string"`)},
		{Name: "meta", Type: json.RawMessage(`{"type":"record","name":"Meta","fields":[{"name":"src","type":"string"}]}`)},
	}}
	ok := `[{"name":"id","type":"string","doc":"d"},{"name":"meta","type":{"type":"record","name":"Meta","fields":[{"name":"src","type":"string"}]}}]`
	vs := violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", ok))}, cfg)
	wantOnly(t, vs)

	missing := `[{"name":"id","type":"string"}]`
	vs = violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", missing))}, cfg)
	wantRule(t, vs, "L7", p, `"meta" is missing`)
	wantOnly(t, vs, "L7")

	wrongType := `[{"name":"id","type":"long"},{"name":"meta","type":{"type":"record","name":"Meta","fields":[{"name":"src","type":"string"}]}}]`
	vs = violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", wrongType))}, cfg)
	wantRule(t, vs, "L7", p, `"id"`)
	wantOnly(t, vs, "L7")

	changedNamed := `[{"name":"id","type":"string"},{"name":"meta","type":{"type":"record","name":"Meta","fields":[{"name":"src","type":"int"}]}}]`
	vs = violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", changedNamed))}, cfg)
	wantRule(t, vs, "L7", p, `"meta"`)
	wantOnly(t, vs, "L7")
}

func TestL8Uniqueness(t *testing.T) {
	// EventName under two producers.
	tree := fstest.MapFS{
		"billing/OrderPlaced/OrderPlaced-1.0.avsc": file(sch("OrderPlaced", "b.v1", "B.PLACED", f0)),
		"orders/OrderPlaced/OrderPlaced-1.0.avsc":  file(sch("OrderPlaced", "o.v1", "O.PLACED", f0)),
	}
	vs := violations(t, tree, Config{})
	wantRule(t, vs, "L8", "orders/OrderPlaced/OrderPlaced-1.0.avsc", `producer "billing"`)
	wantOnly(t, vs, "L8")

	// eventType changes between versions.
	tree = fstest.MapFS{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc": file(sch("OrderPlaced", "o.v1", "ORDER.PLACED", f0)),
		"orders/OrderPlaced/OrderPlaced-1.1.avsc": file(sch("OrderPlaced", "o.v1", "ORDER.CREATED", f1)),
	}
	vs = violations(t, tree, Config{})
	wantRule(t, vs, "L8", "orders/OrderPlaced/OrderPlaced-1.1.avsc", `"ORDER.CREATED"`)
	wantOnly(t, vs, "L8", "L11") // L11 (Phase 3) may also report the eventType change

	// Two EventNames share an eventType.
	tree = fstest.MapFS{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc":   file(sch("OrderPlaced", "o.v1", "ORDER", f0)),
		"orders/OrderShipped/OrderShipped-1.0.avsc": file(sch("OrderShipped", "o.v1", "ORDER", f0)),
	}
	vs = violations(t, tree, Config{})
	wantRule(t, vs, "L8", "orders/OrderShipped/OrderShipped-1.0.avsc", `"OrderPlaced"`)
	wantOnly(t, vs, "L8")
}

func TestL9DuplicateFingerprint(t *testing.T) {
	// Pitfall: a "minor" that only changes a default has the same fingerprint.
	tree := fstest.MapFS{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc": file(sch("OrderPlaced", "o.v1", "E", `[{"name":"n","type":"int","default":1}]`)),
		"orders/OrderPlaced/OrderPlaced-1.1.avsc": file(sch("OrderPlaced", "o.v1", "E", `[{"name":"n","type":"int","default":2}]`)),
	}
	vs := violations(t, tree, Config{})
	wantRule(t, vs, "L9", "orders/OrderPlaced/OrderPlaced-1.1.avsc", "OrderPlaced-1.0.avsc")
	wantOnly(t, vs, "L9", "L11")

	// Pitfall: changing only logicalType keeps the fingerprint.
	tree = fstest.MapFS{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc": file(sch("OrderPlaced", "o.v1", "E", `[{"name":"t","type":"long"}]`)),
		"orders/OrderPlaced/OrderPlaced-1.1.avsc": file(sch("OrderPlaced", "o.v1", "E", `[{"name":"t","type":{"type":"long","logicalType":"timestamp-millis"}}]`)),
	}
	vs = violations(t, tree, Config{})
	wantRule(t, vs, "L9", "orders/OrderPlaced/OrderPlaced-1.1.avsc", "fingerprint")
}

func TestL10Versions(t *testing.T) {
	d := "orders/OrderPlaced"
	v := func(major, minor int, fields string) (string, *fstest.MapFile) {
		return fmt.Sprintf("%s/OrderPlaced-%d.%d.avsc", d, major, minor),
			file(sch("OrderPlaced", fmt.Sprintf("o.v%d", major), "E", fields))
	}
	tree := func(entries ...any) fstest.MapFS {
		m := fstest.MapFS{}
		for i := 0; i < len(entries); i += 2 {
			m[entries[i].(string)] = entries[i+1].(*fstest.MapFile)
		}
		return m
	}
	marker := func(major int) (string, *fstest.MapFile) {
		return fmt.Sprintf("%s/OrderPlaced-%d.retired", d, major), file(nil)
	}
	p10, s10 := v(1, 0, f0)
	p11, s11 := v(1, 1, f1)
	p12, s12 := v(1, 2, f2)
	p20, s20 := v(2, 0, `[{"name":"x","type":"long"}]`)
	p30, s30 := v(3, 0, `[{"name":"y","type":"long"}]`)
	p00, s00 := v(0, 0, f0)
	m1, sm1 := marker(1)

	t.Run("major 0", func(t *testing.T) {
		vs := violations(t, tree(p00, s00), Config{})
		wantRule(t, vs, "L10", p00, "≥ 1")
		wantOnly(t, vs, "L10")
	})
	t.Run("missing major", func(t *testing.T) {
		vs := violations(t, tree(p20, s20), Config{})
		wantRule(t, vs, "L10", d, "major 1 is missing")
		wantOnly(t, vs, "L10")
	})
	t.Run("retired marker fills the gap", func(t *testing.T) {
		vs := violations(t, tree(m1, sm1, p20, s20), Config{})
		wantOnly(t, vs)
	})
	t.Run("retired but still has files", func(t *testing.T) {
		vs := violations(t, tree(m1, sm1, p10, s10), Config{})
		wantRule(t, vs, "L10", m1, "still has schema files")
		wantOnly(t, vs, "L10")
	})
	t.Run("three live majors", func(t *testing.T) {
		vs := violations(t, tree(p10, s10, p20, s20, p30, s30), Config{})
		wantRule(t, vs, "L10", d, "3 live majors")
		wantOnly(t, vs, "L10")
	})
	t.Run("two live majors after retiring one", func(t *testing.T) {
		vs := violations(t, tree(m1, sm1, p20, s20, p30, s30), Config{})
		wantOnly(t, vs)
	})
	t.Run("minor gap", func(t *testing.T) {
		vs := violations(t, tree(p10, s10, p12, s12), Config{})
		wantRule(t, vs, "L10", d, "minor 1 is missing")
		wantOnly(t, vs, "L10", "L11")
	})
	t.Run("minors not from 0", func(t *testing.T) {
		vs := violations(t, tree(p11, s11), Config{})
		wantRule(t, vs, "L10", d, "minor 0 is missing")
		wantOnly(t, vs, "L10")
	})
}

func TestL12Files(t *testing.T) {
	base := validTree()
	base["orders/OrderPlaced/OrderPlaced-1.2.avcs"] = file([]byte("typo"))
	base["orders/OrderPlaced/notes.txt"] = file([]byte("x"))
	base["top.json"] = file([]byte("{}"))
	vs := violations(t, base, Config{})
	wantRule(t, vs, "L12", "orders/OrderPlaced/OrderPlaced-1.2.avcs", "unexpected file")
	wantRule(t, vs, "L12", "orders/OrderPlaced/notes.txt", "unexpected file")
	wantRule(t, vs, "L12", "top.json", "unexpected file")
	wantOnly(t, vs, "L12")

	// Markers: must be empty, well named, in the right place.
	m := validTree()
	m["orders/OrderPlaced/OrderPlaced-3.retired"] = file([]byte("not empty"))
	m["orders/OrderPlaced/OrderPlaced-x.retired"] = file(nil)
	m["orders/OrderShipped.retired"] = file(nil)
	m["orders/OrderPlaced/OrderShipped-1.retired"] = file(nil)
	vs = violations(t, m, Config{})
	wantRule(t, vs, "L12", "orders/OrderPlaced/OrderPlaced-3.retired", "empty")
	wantRule(t, vs, "L12", "orders/OrderPlaced/OrderPlaced-x.retired", "marker")
	wantRule(t, vs, "L12", "orders/OrderShipped.retired", "marker")
	wantRule(t, vs, "L2", "orders/OrderPlaced/OrderShipped-1.retired", "directory")
}

func TestL13UnionDefault(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	bad := `[{"name":"note","type":["null","string"],"default":"x"}]`
	vs := violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", bad))}, Config{})
	wantRule(t, vs, "L13", p, "note")
	wantOnly(t, vs, "L13")

	nested := `[{"name":"in","type":{"type":"record","name":"In","fields":[{"name":"c","type":["null","long"],"default":5}]}}]`
	vs = violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", nested))}, Config{})
	wantRule(t, vs, "L13", p, "in.c")

	good := `[{"name":"note","type":["string","null"],"default":"x"}]`
	vs = violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", good))}, Config{})
	wantOnly(t, vs)
}

func TestL14AmbiguousUnion(t *testing.T) {
	p := "orders/OrderPlaced/OrderPlaced-1.0.avsc"
	rec := func(n string) string {
		return `{"type":"record","name":"` + n + `","fields":[{"name":"x","type":"int"}]}`
	}
	bad := map[string]string{
		"two records":       `["null",` + rec("A") + `,` + rec("B") + `]`,
		"record and map":    `[` + rec("A") + `,{"type":"map","values":"int"}]`,
		"enum and string":   `[{"type":"enum","name":"E","symbols":["A"]},"string"]`,
		"fixed and bytes":   `[{"type":"fixed","name":"F","size":2},"bytes"]`,
		"date and ts":       `[{"type":"int","logicalType":"date"},{"type":"long","logicalType":"timestamp-millis"}]`,
		"nested in array":   `{"type":"array","items":[` + rec("A") + `,` + rec("B") + `]}`,
		"two decimals":      `[{"type":"bytes","logicalType":"decimal","precision":4,"scale":2},{"type":"fixed","name":"D","size":4,"logicalType":"decimal","precision":4,"scale":2}]`,
		"time-millis/micro": `[{"type":"int","logicalType":"time-millis"},{"type":"long","logicalType":"time-micros"}]`,
	}
	for name, typ := range bad {
		t.Run(name, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", `[{"name":"u","type":`+typ+`}]`))}, Config{})
			wantRule(t, vs, "L14", p, "both decode to")
			wantOnly(t, vs, "L14")
		})
	}
	good := map[string]string{
		"nullable":        `["null","string"]`,
		"distinct kinds":  `["null","int","long","float","double","boolean","bytes","string",` + rec("A") + `,{"type":"array","items":"int"}]`,
		"recursive tree":  `["null","OrderPlaced"]`,
		"uuid-fixed+fix ": `[{"type":"fixed","name":"U","size":16,"logicalType":"uuid"},{"type":"fixed","name":"F","size":16}]`,
	}
	// Avro itself forbids two unnamed branches of the same type, so the
	// parser rejects these (L3) before L14 is needed.
	avroRejects := map[string]string{
		"uuid and string": `[{"type":"string","logicalType":"uuid"},"string"]`,
		"two arrays":      `[{"type":"array","items":"int"},{"type":"array","items":"string"}]`,
		"long and ts":     `["long",{"type":"long","logicalType":"timestamp-millis"}]`,
		"bytes and dec":   `["bytes",{"type":"bytes","logicalType":"decimal","precision":4,"scale":2}]`,
	}
	for name, typ := range avroRejects {
		t.Run("avro rejects "+name, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", `[{"name":"u","type":`+typ+`}]`))}, Config{})
			wantRule(t, vs, "L3", p, "duplicate union type")
			wantOnly(t, vs, "L3")
		})
	}
	for name, typ := range good {
		t.Run(name, func(t *testing.T) {
			vs := violations(t, fstest.MapFS{p: file(sch("OrderPlaced", "a.v1", "E", `[{"name":"u","type":`+typ+`}]`))}, Config{})
			wantOnly(t, vs)
		})
	}
}

func TestViolationsAggregatedAndSorted(t *testing.T) {
	tree := fstest.MapFS{
		"zeta/ZEvent/ZEvent-1.0.avsc":             file([]byte(`{`)),
		"orders/OrderPlaced/OrderPlaced-1.0.avsc": file(sch("OrderPlaced", "o.v2", "", f0)),
		"orders/stray.txt":                        file(nil),
	}
	vs := violations(t, tree, Config{})
	var got []string
	for _, v := range vs {
		got = append(got, v.Rule+" "+v.Path)
	}
	want := []string{
		"L5 orders/OrderPlaced/OrderPlaced-1.0.avsc",
		"L6 orders/OrderPlaced/OrderPlaced-1.0.avsc",
		"L12 orders/stray.txt",
		"L3 zeta/ZEvent/ZEvent-1.0.avsc",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("violations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	_, err := Load(tree, Config{})
	msg := err.Error()
	if !strings.Contains(msg, "4 violations") || !strings.Contains(msg, "L12  orders/stray.txt") {
		t.Errorf("LoadError.Error() = %q", msg)
	}
}

func TestConfigErrors(t *testing.T) {
	bad := map[string]Config{
		"envelope bad json":   {Envelope: []EnvelopeField{{Name: "a", Type: json.RawMessage(`{`)}}},
		"envelope bad type":   {Envelope: []EnvelopeField{{Name: "a", Type: json.RawMessage(`"nope"`)}}},
		"envelope no name":    {Envelope: []EnvelopeField{{Name: "", Type: json.RawMessage(`"string"`)}}},
		"envelope duplicate":  {Envelope: []EnvelopeField{{Name: "a", Type: json.RawMessage(`"string"`)}, {Name: "a", Type: json.RawMessage(`"int"`)}}},
		"prefix trailing dot": {NamespacePrefix: "com.ex."},
		"prefix bad segment":  {NamespacePrefix: "com.1ex"},
		"reserved attribute":  {EventTypeAttribute: "namespace"},
	}
	for name, cfg := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := Load(validTree(), cfg)
			var ce *ConfigError
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v (%T), want *ConfigError", err, err)
			}
		})
	}
}

type errFS struct{}

func (errFS) Open(string) (fs.File, error) { return nil, fs.ErrPermission }

func TestLoadIOError(t *testing.T) {
	_, err := Load(errFS{}, Config{})
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("err = %v, want wrapping fs.ErrPermission", err)
	}
	var le *LoadError
	if errors.As(err, &le) {
		t.Fatal("I/O error must not be a LoadError")
	}
}

func TestConfigErrorMessage(t *testing.T) {
	_, err := Load(validTree(), Config{Envelope: []EnvelopeField{{Name: "a", Type: json.RawMessage(`"nope"`)}}})
	var ce *ConfigError
	if !errors.As(err, &ce) || ce.Unwrap() == nil {
		t.Fatalf("err = %v, want ConfigError with cause", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "invalid config") || !strings.Contains(msg, `"a"`) {
		t.Errorf("message = %q", msg)
	}
	_, err = Load(validTree(), Config{NamespacePrefix: "bad."})
	if !errors.As(err, &ce) || ce.Unwrap() != nil || !strings.Contains(err.Error(), "bad.") {
		t.Errorf("prefix error = %v", err)
	}
}

func TestParseVersion(t *testing.T) {
	ok := map[string]Version{"1.0": {1, 0}, "1.1": {1, 1}, "2.13": {2, 13}, "10.0": {10, 0}}
	for in, want := range ok {
		if got, err := ParseVersion(in); err != nil || got != want {
			t.Errorf("ParseVersion(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	bad := []string{"", "1", "v1.1", "1.1.0", "01.1", "1.01", " 1.1", "1.1 ", "0.1", "-1.0", "1.-1", "+1.0", "1.", ".1", "a.b",
		"99999999999999999999.0"}
	for _, in := range bad {
		if v, err := ParseVersion(in); !errors.Is(err, ErrInvalidVersion) || v != (Version{}) {
			t.Errorf("ParseVersion(%q) = %v, %v; want ErrInvalidVersion", in, v, err)
		}
	}
	_, err := ParseVersion("v1.1")
	if want := `avroschema: invalid version "v1.1": want <major>.<minor>, e.g. 1.2`; err.Error() != want {
		t.Errorf("message %q", err)
	}
	// Round trip with String.
	if v, _ := ParseVersion(Version{3, 7}.String()); v != (Version{3, 7}) {
		t.Errorf("round trip: %v", v)
	}
}
