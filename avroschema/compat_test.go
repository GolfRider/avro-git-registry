package avroschema

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

// rec builds an OrderPlaced v1 schema with the given fields JSON.
func rec(fields string) string {
	return `{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"ORDER.PLACED","fields":` + fields + `}`
}

func mustSchema(t *testing.T, raw string) *Schema {
	t.Helper()
	s, err := ParseSchema([]byte(raw), Config{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func rules(vs []Violation) string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Rule)
	}
	return strings.Join(out, ",")
}

func wantCompat(t *testing.T, prev, next string, wantRules string, substr string) {
	t.Helper()
	vs := CheckAppendOnly(mustSchema(t, prev), mustSchema(t, next))
	if got := rules(vs); got != wantRules {
		t.Fatalf("rules = %q, want %q; violations:\n%s", got, wantRules, dump(vs))
	}
	if substr != "" && !strings.Contains(dump(vs), substr) {
		t.Errorf("violations do not mention %q:\n%s", substr, dump(vs))
	}
}

const (
	base     = `[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null}]`
	appended = `[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null},{"name":"qty","type":"int","default":0}]`
)

func TestAppendOnlyPasses(t *testing.T) {
	wantCompat(t, rec(base), rec(appended), "", "")
	// doc changes are ignored.
	wantCompat(t, rec(base), rec(`[{"name":"id","type":"string","doc":"the id"},{"name":"note","type":["null","string"],"default":null},{"name":"x","type":"long","default":1}]`), "", "")
	// Known limit: a change of meaning with the same type passes.
	wantCompat(t,
		rec(`[{"name":"amount","type":"long","doc":"cents"}]`),
		rec(`[{"name":"amount","type":"long","doc":"dollars"},{"name":"x","type":"int","default":0}]`), "", "")
}

func TestC1FullName(t *testing.T) {
	next := strings.Replace(rec(appended), `"OrderPlaced"`, `"OrderCreated"`, 1)
	wantCompat(t, rec(base), next, "C1", "OrderCreated")
	next = strings.Replace(rec(appended), "com.ex.v1", "com.ex.v2", 1)
	wantCompat(t, rec(base), next, "C1", "com.ex.v2")
}

func TestC2FieldsAndOrder(t *testing.T) {
	wantCompat(t, rec(base), rec(`[{"name":"id","type":"string"}]`), "C2", `"note" was removed`)
	wantCompat(t, rec(base), rec(`[{"name":"note","type":["null","string"],"default":null},{"name":"id","type":"string"}]`), "C2,C2", "moved")
	wantCompat(t, rec(base), rec(`[{"name":"x","type":"int","default":0},{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null}]`), "C2,C2", "moved")
}

func TestC3FieldUnchanged(t *testing.T) {
	cases := map[string]string{
		"type":            `[{"name":"id","type":"long"},{"name":"note","type":["null","string"],"default":null},{"name":"x","type":"int","default":0}]`,
		"optional→req":    `[{"name":"id","type":"string"},{"name":"note","type":"string","default":""},{"name":"x","type":"int","default":0}]`,
		"order":           `[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null,"order":"descending"},{"name":"x","type":"int","default":0}]`,
		"default added":   `[{"name":"id","type":"string","default":"none"},{"name":"note","type":["null","string"],"default":null},{"name":"x","type":"int","default":0}]`,
		"aliases":         `[{"name":"id","type":"string","aliases":["ident"]},{"name":"note","type":["null","string"],"default":null},{"name":"x","type":"int","default":0}]`,
		"logicalType":     `[{"name":"id","type":{"type":"string","logicalType":"uuid"}},{"name":"note","type":["null","string"],"default":null},{"name":"x","type":"int","default":0}]`,
		"custom property": `[{"name":"id","type":"string","pii":true},{"name":"note","type":["null","string"],"default":null},{"name":"x","type":"int","default":0}]`,
	}
	for name, next := range cases {
		t.Run(name, func(t *testing.T) {
			wantCompat(t, rec(base), rec(next), "C3", "changed")
		})
	}
}

func TestC4NamedTypes(t *testing.T) {
	// Pitfall: a named type changed in its definition is hidden from C3 at
	// fields that only reference it by name.
	prev := rec(`[{"name":"a","type":{"type":"record","name":"Addr","fields":[{"name":"city","type":"string"}]}},{"name":"b","type":"Addr"}]`)
	next := rec(`[{"name":"a","type":{"type":"record","name":"Addr","fields":[{"name":"city","type":"string"},{"name":"zip","type":"string","default":""}]}},{"name":"b","type":"Addr"},{"name":"x","type":"int","default":0}]`)
	wantCompat(t, prev, next, "C4", "com.ex.v1.Addr")

	// Adding an enum symbol is a change of a named type.
	prevE := rec(`[{"name":"s","type":{"type":"enum","name":"Status","symbols":["A"]}}]`)
	nextE := rec(`[{"name":"s","type":{"type":"enum","name":"Status","symbols":["A","B"]}},{"name":"x","type":"int","default":0}]`)
	wantCompat(t, prevE, nextE, "C4", "Status")

	// Short vs full reference names are the same type.
	prevR := rec(`[{"name":"a","type":{"type":"enum","name":"E","symbols":["A"]}},{"name":"b","type":"E"}]`)
	nextR := rec(`[{"name":"a","type":{"type":"enum","name":"E","symbols":["A"]}},{"name":"b","type":"com.ex.v1.E"},{"name":"x","type":"int","default":0}]`)
	wantCompat(t, prevR, nextR, "", "")

	// A new field may introduce a new named type.
	nextN := rec(`[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null},{"name":"m","type":["null",{"type":"record","name":"Meta","fields":[{"name":"k","type":"string"}]}],"default":null}]`)
	wantCompat(t, rec(base), nextN, "", "")
}

func TestC5NewFieldDefault(t *testing.T) {
	wantCompat(t, rec(base), rec(`[{"name":"id","type":"string"},{"name":"note","type":["null","string"],"default":null},{"name":"qty","type":"int"}]`), "C5", `"qty"`)
}

func TestC6EventType(t *testing.T) {
	next := strings.Replace(rec(appended), "ORDER.PLACED", "ORDER.CREATED", 1)
	wantCompat(t, rec(base), next, "C6", "ORDER.CREATED")
}

func TestC7LibraryDisagreement(t *testing.T) {
	prev, next := mustSchema(t, rec(base)), mustSchema(t, rec(appended))
	fail := func(w, r *avroSchema) error { return errors.New("boom") }
	vs := appendOnly(prev.avro, next.avro, prev.EventType, next.EventType, fail)
	// Both directions fail, so both are reported.
	if rules(vs) != "C7,C7" || !strings.Contains(vs[0].Msg, "disagree") {
		t.Fatalf("violations: %v", vs)
	}
	// C7 is skipped when C1–C6 already failed.
	bad := mustSchema(t, rec(`[{"name":"id","type":"long"}]`))
	vs = appendOnly(prev.avro, bad.avro, prev.EventType, bad.EventType, fail)
	if strings.Contains(rules(vs), "C7") {
		t.Fatalf("C7 reported despite C1–C6 failures: %v", vs)
	}
}

func TestCheckAppendOnlyAllChecksRun(t *testing.T) {
	// Several problems at once: all are reported.
	next := `{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"X","fields":[{"name":"id","type":"long"},{"name":"note","type":["null","string"],"default":null},{"name":"q","type":"int"}]}`
	wantCompat(t, rec(base), next, "C3,C5,C6", "")
}

func TestParseSchema(t *testing.T) {
	s := mustSchema(t, rec(base))
	if s.EventType != "ORDER.PLACED" || s.Fingerprint == 0 || len(s.Canonical) == 0 || string(s.Raw) != rec(base) {
		t.Errorf("schema = %+v", s)
	}
	if _, err := ParseSchema([]byte(`{`), Config{}); err == nil {
		t.Error("want parse error")
	}
	custom, err := ParseSchema([]byte(`{"type":"record","name":"R","kind":"K","fields":[]}`), Config{EventTypeAttribute: "kind"})
	if err != nil || custom.EventType != "K" {
		t.Errorf("custom attribute: %v %v", custom, err)
	}
}

func TestL11WiredIntoLoad(t *testing.T) {
	d := "orders/OrderPlaced/OrderPlaced-"
	ok := fstest.MapFS{
		d + "1.0.avsc": file([]byte(rec(base))),
		d + "1.1.avsc": file([]byte(rec(appended))),
	}
	if vs := violations(t, ok, Config{}); len(vs) != 0 {
		t.Fatalf("valid evolution: %s", dump(vs))
	}

	bad := fstest.MapFS{
		d + "1.0.avsc": file([]byte(rec(base))),
		d + "1.1.avsc": file([]byte(rec(appended))),
		d + "1.2.avsc": file([]byte(rec(`[{"name":"id","type":"string"},{"name":"qty","type":"int","default":0}]`))),
	}
	vs := violations(t, bad, Config{})
	wantRule(t, vs, "L11", d+"1.2.avsc", `C2: field "note"`)
	for _, v := range vs {
		if v.Path == d+"1.1.avsc" {
			t.Errorf("1.1 is valid against 1.0 but got %s", v)
		}
	}

	// Each major is checked separately: 2.0 is not compared with 1.x.
	majors := fstest.MapFS{
		d + "1.0.avsc": file([]byte(rec(base))),
		d + "2.0.avsc": file([]byte(strings.Replace(rec(`[{"name":"id","type":"long"}]`), "com.ex.v1", "com.ex.v2", 1))),
	}
	if vs := violations(t, majors, Config{}); len(vs) != 0 {
		t.Fatalf("new major: %s", dump(vs))
	}
}

func ExampleCheckAppendOnly() {
	prev, _ := ParseSchema([]byte(`{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"ORDER.PLACED",
		"fields":[{"name":"id","type":"string"}]}`), Config{})
	next, _ := ParseSchema([]byte(`{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"ORDER.PLACED",
		"fields":[{"name":"id","type":"long"},{"name":"qty","type":"int"}]}`), Config{})
	for _, v := range CheckAppendOnly(prev, next) {
		fmt.Println(v.Rule, v.Msg)
	}
	// Output:
	// C3 field "id" changed: was {"name":"id","type":"string"}, now {"name":"id","type":"long"}
	// C5 new field "qty" has no default
}

func TestCheckAppendOnlyGuards(t *testing.T) {
	r := mustSchema(t, rec(base))
	s := mustSchema(t, `"string"`)
	if vs := CheckAppendOnly(s, s); rules(vs) != "C1" || !strings.Contains(vs[0].Msg, "records") {
		t.Errorf("non-record: %v", vs)
	}
	if vs := CheckAppendOnly(r, &Schema{Path: "x"}); rules(vs) != "C1" || vs[0].Path != "x" {
		t.Errorf("hand-built schema: %v", vs)
	}
	if vs := CheckAppendOnly(nil, nil); rules(vs) != "C1" {
		t.Errorf("nil: %v", vs)
	}
}
