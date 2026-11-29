package avroschema

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

// TestClassesMatchLibrary pins our decoded-Go-type table (used by L14) to
// what the library really decodes. If a library upgrade changes a type,
// this test fails instead of L14 silently going wrong.
func TestClassesMatchLibrary(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		typ    string
		sample any
	}{
		{`"boolean"`, true},
		{`"int"`, int32(1)},
		{`"long"`, int64(1)},
		{`"float"`, float32(1)},
		{`"double"`, 1.0},
		{`"bytes"`, []byte{1}},
		{`"string"`, "s"},
		{`{"type":"enum","name":"E","symbols":["A"]}`, "A"},
		{`{"type":"fixed","name":"F","size":2}`, []byte{1, 2}},
		{`{"type":"array","items":"int"}`, []any{int32(1)}},
		{`{"type":"map","values":"int"}`, map[string]any{"k": int32(1)}},
		{`{"type":"record","name":"R","fields":[{"name":"x","type":"int"}]}`, map[string]any{"x": int32(1)}},
		{`{"type":"bytes","logicalType":"decimal","precision":5,"scale":2}`, big.NewRat(1, 4)},
		{`{"type":"fixed","name":"D","size":8,"logicalType":"decimal","precision":5,"scale":2}`, big.NewRat(1, 4)},
		{`{"type":"string","logicalType":"uuid"}`, "123e4567-e89b-12d3-a456-426614174000"},
		{`{"type":"fixed","name":"U","size":16,"logicalType":"uuid"}`, [16]byte{1}},
		{`{"type":"int","logicalType":"date"}`, ts},
		{`{"type":"int","logicalType":"time-millis"}`, time.Second},
		{`{"type":"long","logicalType":"time-micros"}`, time.Second},
		{`{"type":"long","logicalType":"timestamp-millis"}`, ts},
		{`{"type":"long","logicalType":"timestamp-micros"}`, ts},
		{`{"type":"long","logicalType":"timestamp-nanos"}`, ts},
		{`{"type":"long","logicalType":"local-timestamp-millis"}`, ts},
		{`{"type":"long","logicalType":"local-timestamp-micros"}`, ts},
		{`{"type":"long","logicalType":"local-timestamp-nanos"}`, ts},
		{`{"type":"fixed","name":"Du","size":12,"logicalType":"duration"}`, [12]byte{}},
		// A logical type on the wrong base type is ignored: decodes as base.
		{`{"type":"string","logicalType":"date"}`, "s"},
		{`{"type":"long","logicalType":"made-up"}`, int64(1)},
	}
	for _, tt := range tests {
		t.Run(tt.typ, func(t *testing.T) {
			a := mustParseSchema(t, `{"type":"record","name":"T","fields":[{"name":"f","type":["null",`+tt.typ+`]}]}`)
			if len(a.info.unions) != 1 {
				t.Fatalf("unions = %d, want 1", len(a.info.unions))
			}
			want := a.info.unions[0].classes[1]
			body, err := a.appendEncode(nil, map[string]any{"f": tt.sample})
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			out, rest, err := a.decode(body)
			if err != nil || len(rest) != 0 {
				t.Fatalf("decode: %v rest=%d", err, len(rest))
			}
			if got := fmt.Sprintf("%T", out["f"]); got != want {
				t.Errorf("library decodes %s, our class says %s", got, want)
			}
		})
	}
}

func TestInspectTopLevel(t *testing.T) {
	a := mustParseSchema(t, orderPlacedSchema)
	if a.info.kind != "record" || a.info.fullName != "com.example.orders.v1.OrderPlaced" {
		t.Fatalf("kind=%q fullName=%q", a.info.kind, a.info.fullName)
	}
	if a.info.props["eventType"] != "ORDER.PLACED" {
		t.Errorf("props = %v", a.info.props)
	}
	var names []string
	for _, f := range a.info.fields {
		names = append(names, f.name)
	}
	if strings.Join(names, ",") != "orderId,qty,total,ts,note" {
		t.Errorf("fields = %v", names)
	}
	if a.info.fields[4].hasDefault != true || a.info.fields[0].hasDefault {
		t.Errorf("hasDefault wrong")
	}

	p := mustParseSchema(t, `"string"`)
	if p.info.kind != "string" || p.info.fullName != "" || p.info.fields != nil {
		t.Errorf("primitive top-level: %+v", p.info)
	}
}

func TestNormalizationResolvesNames(t *testing.T) {
	short := mustParseSchema(t, `{"type":"record","name":"R","namespace":"n.v1","fields":[
		{"name":"a","type":{"type":"enum","name":"E","symbols":["A"]}},
		{"name":"b","type":"E"}]}`)
	full := mustParseSchema(t, `{"type":"record","name":"R","namespace":"n.v1","fields":[
		{"name":"a","type":{"type":"enum","name":"n.v1.E","symbols":["A"]}},
		{"name":"b","type":"n.v1.E"}]}`)
	for i := range short.info.fields {
		if short.info.fields[i].normalized != full.info.fields[i].normalized {
			t.Errorf("field %d:\n%s\n%s", i, short.info.fields[i].normalized, full.info.fields[i].normalized)
		}
	}
	if short.info.namedTypes["n.v1.E"].normalized != full.info.namedTypes["n.v1.E"].normalized {
		t.Error("named type definitions differ")
	}
	if got := short.info.fields[1].typeNorm; got != `"n.v1.E"` {
		t.Errorf("reference typeNorm = %s", got)
	}
}

func TestNormalizationIgnoresDocEverywhere(t *testing.T) {
	a := mustParseSchema(t, `{"type":"record","name":"R","doc":"x","fields":[
		{"name":"a","doc":"x","type":{"type":"record","name":"In","doc":"x","fields":[{"name":"b","doc":"x","type":"int"}]}}]}`)
	b := mustParseSchema(t, `{"type":"record","name":"R","fields":[
		{"name":"a","type":{"type":"record","name":"In","fields":[{"name":"b","type":"int"}]}}]}`)
	if a.info.fields[0].normalized != b.info.fields[0].normalized {
		t.Errorf("field differs by doc")
	}
	if a.info.namedTypes["In"].normalized != b.info.namedTypes["In"].normalized {
		t.Errorf("nested definition differs by doc:\n%s\n%s", a.info.namedTypes["In"].normalized, b.info.namedTypes["In"].normalized)
	}
}

func TestNormalizationSeesEverythingElse(t *testing.T) {
	base := `{"type":"record","name":"R","fields":[{"name":"a","type":"long","default":9007199254740993}]}`
	variants := map[string]string{
		"default (beyond float64 precision)": `{"type":"record","name":"R","fields":[{"name":"a","type":"long","default":9007199254740992}]}`,
		"order":                              `{"type":"record","name":"R","fields":[{"name":"a","type":"long","default":9007199254740993,"order":"descending"}]}`,
		"aliases":                            `{"type":"record","name":"R","fields":[{"name":"a","type":"long","default":9007199254740993,"aliases":["z"]}]}`,
		"logicalType":                        `{"type":"record","name":"R","fields":[{"name":"a","type":{"type":"long","logicalType":"timestamp-millis"},"default":9007199254740993}]}`,
		"custom prop":                        `{"type":"record","name":"R","fields":[{"name":"a","type":"long","default":9007199254740993,"x-pii":true}]}`,
	}
	b := mustParseSchema(t, base)
	for name, v := range variants {
		a := mustParseSchema(t, v)
		if a.info.fields[0].normalized == b.info.fields[0].normalized {
			t.Errorf("%s: change not visible in normalized form %s", name, a.info.fields[0].normalized)
		}
	}
	if !strings.Contains(b.info.fields[0].normalized, "9007199254740993") {
		t.Errorf("long default lost precision: %s", b.info.fields[0].normalized)
	}
}

func TestUnionsRecorded(t *testing.T) {
	a := mustParseSchema(t, `{"type":"record","name":"R","namespace":"n","fields":[
		{"name":"a","type":["null","string"],"default":null},
		{"name":"b","type":{"type":"record","name":"In","fields":[{"name":"c","type":["null","long"]}]}},
		{"name":"d","type":{"type":"array","items":["null","In"]}},
		{"name":"e","type":{"type":"map","values":["int","string"]}}]}`)
	var got []string
	for _, u := range a.info.unions {
		got = append(got, u.path+"="+strings.Join(u.branches, "|")+"/"+strings.Join(u.classes, "|"))
	}
	want := []string{
		"a=null|string/<nil>|string",
		"b.c=null|long/<nil>|int64",
		"d[]=null|n.In/<nil>|map[string]interface {}",
		"e{}=int|string/int32|string",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("unions:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestFirstBranchDefault(t *testing.T) {
	tests := []struct {
		name, fieldType, def string
		ok                   bool
		parseErr             bool // the library itself rejects it (fails L3)
	}{
		{"null first, null default", `["null","string"]`, `null`, true, false},
		{"string first, string default", `["string","null"]`, `"x"`, true, false},
		{"null first, string default", `["null","string"]`, `"x"`, false, false},
		{"int first, string default", `["int","string"]`, `"x"`, false, false},
		{"long first, int default", `["long","string"]`, `5`, true, false},
		{"record first, record default", `[{"type":"record","name":"P","fields":[{"name":"x","type":"int"}]},"null"]`, `{"x":1}`, true, false},
		{"fixed first, wrong size", `[{"type":"fixed","name":"F","size":2},{"type":"bytes","logicalType":"decimal","precision":4,"scale":0}]`, `"\u0001"`, false, false},
		{"fixed first, right size", `[{"type":"fixed","name":"F","size":2},"null"]`, `"\u0001\u00ff"`, true, false},
		{"array first", `[{"type":"array","items":"int"},"null"]`, `[1,2]`, true, false},
		// The library accepts "NaN" for a plain double but rejects it as a
		// union default; stricter is safe (the file fails L3).
		{"double first, NaN", `["double","null"]`, `"NaN"`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := parseSchema([]byte(`{"type":"record","name":"R","fields":[{"name":"f","type":` + tt.fieldType + `,"default":` + tt.def + `}]}`))
			if tt.parseErr {
				if err == nil {
					t.Fatal("expected the library to reject this at parse")
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			u := a.info.unions[len(a.info.unions)-1]
			if (u.defaultErr == nil) != tt.ok {
				t.Errorf("defaultErr = %v, want ok=%v", u.defaultErr, tt.ok)
			}
		})
	}
}

func TestNormalizeTypeIn(t *testing.T) {
	typ, named, err := normalizeTypeIn([]byte(`{"type":"record","name":"Meta","fields":[{"name":"id","type":"string"}]}`), "com.x.v1")
	if err != nil {
		t.Fatal(err)
	}
	if typ != `"com.x.v1.Meta"` {
		t.Errorf("type = %s", typ)
	}
	if _, ok := named["com.x.v1.Meta"]; !ok || len(named) != 1 {
		t.Errorf("named = %v", named)
	}
	typ, _, err = normalizeTypeIn([]byte(`"string"`), "")
	if err != nil || typ != `"string"` {
		t.Errorf("string: %s %v", typ, err)
	}
	if _, _, err := normalizeTypeIn([]byte(`"nope"`), ""); err == nil {
		t.Error("expected error for unknown type")
	}
}

func TestCheckCompatOrder(t *testing.T) {
	// Pins the (writer, reader) order: a field added without a default
	// cannot be read from old data, but new data can be read by old readers.
	v0 := mustParseSchema(t, `{"type":"record","name":"R","fields":[{"name":"a","type":"string"}]}`)
	v1 := mustParseSchema(t, `{"type":"record","name":"R","fields":[{"name":"a","type":"string"},{"name":"b","type":"int"}]}`)
	if err := checkCompat(v0, v1); err == nil {
		t.Error("writer=v0 reader=v1: want error")
	}
	if err := checkCompat(v1, v0); err != nil {
		t.Errorf("writer=v1 reader=v0: %v", err)
	}
}

func TestFloatDefaults(t *testing.T) {
	// L13 renders float defaults back to JSON for the probe.
	for _, tt := range []struct{ typ, def string }{
		{`["float","null"]`, `1.5`},
		{`["double","null"]`, `2.5e300`},
		{`["double","null"]`, `-0.0`},
	} {
		a := mustParseSchema(t, `{"type":"record","name":"R","fields":[{"name":"f","type":`+tt.typ+`,"default":`+tt.def+`}]}`)
		if err := a.info.unions[0].defaultErr; err != nil {
			t.Errorf("%s default %s: %v", tt.typ, tt.def, err)
		}
	}
	// Non-finite defaults on a plain double survive normalization (as a
	// tagged string, since JSON has no NaN) and stay distinguishable.
	nan := mustParseSchema(t, `{"type":"record","name":"R","fields":[{"name":"f","type":"double","default":"NaN"}]}`)
	inf := mustParseSchema(t, `{"type":"record","name":"R","fields":[{"name":"f","type":"double","default":"Infinity"}]}`)
	if nan.info.fields[0].normalized == inf.info.fields[0].normalized {
		t.Errorf("NaN and Infinity defaults normalize the same: %s", nan.info.fields[0].normalized)
	}
	if !strings.Contains(nan.info.fields[0].normalized, "NaN") {
		t.Errorf("NaN default lost: %s", nan.info.fields[0].normalized)
	}
}

func TestDefaultJSON(t *testing.T) {
	tests := []struct {
		v    any
		want string
	}{
		{nil, `null`},
		{true, `true`},
		{int32(-3), `-3`},
		{int64(1) << 62, `4611686018427387904`},
		{float32(1.5), `1.5`},
		{"a\"b", `"a\"b"`},
		{[]byte{0, 0xff}, `"\u0000ÿ"`},
		{[]any{int32(1), "x"}, `[1,"x"]`},
		{map[string]any{"b": int32(2), "a": nil}, `{"a":null,"b":2}`},
	}
	for _, tt := range tests {
		got, err := defaultJSON(tt.v)
		if err != nil || got != tt.want {
			t.Errorf("defaultJSON(%#v) = %s, %v; want %s", tt.v, got, err, tt.want)
		}
	}
	if _, err := defaultJSON(struct{}{}); err == nil {
		t.Error("unsupported type: want error")
	}
}
