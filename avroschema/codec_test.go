package avroschema

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

const (
	opPath = "orders/OrderPlaced/OrderPlaced-"
	// v1.0 and v1.1 of OrderPlaced; 1.1 appends "qty".
	op10 = `{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"ORDER.PLACED","fields":[
		{"name":"eventType","type":"string"},
		{"name":"id","type":"string"},
		{"name":"note","type":["null","string"],"default":null},
		{"name":"lines","type":{"type":"array","items":{"type":"record","name":"Line","fields":[{"name":"sku","type":"string"}]}},"default":[]},
		{"name":"attrs","type":{"type":"map","values":{"type":"record","name":"Attr","fields":[{"name":"v","type":"string"}]}},"default":{}},
		{"name":"ship","type":["null",{"type":"record","name":"Ship","fields":[{"name":"city","type":"string"}]}],"default":null}]}`
	op11 = `{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"ORDER.PLACED","fields":[
		{"name":"eventType","type":"string"},
		{"name":"id","type":"string"},
		{"name":"note","type":["null","string"],"default":null},
		{"name":"lines","type":{"type":"array","items":{"type":"record","name":"Line","fields":[{"name":"sku","type":"string"}]}},"default":[]},
		{"name":"attrs","type":{"type":"map","values":{"type":"record","name":"Attr","fields":[{"name":"v","type":"string"}]}},"default":{}},
		{"name":"ship","type":["null",{"type":"record","name":"Ship","fields":[{"name":"city","type":"string"}]}],"default":null},
		{"name":"qty","type":"int","default":0}]}`
)

func mustLoad(t testing.TB, files map[string]string) *Set {
	t.Helper()
	m := fstest.MapFS{}
	for p, b := range files {
		m[p] = &fstest.MapFile{Data: []byte(b)}
	}
	set, err := Load(m, Config{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return set
}

func orderSet(t testing.TB, withMinor1 bool) *Set {
	files := map[string]string{opPath + "1.0.avsc": op10}
	if withMinor1 {
		files[opPath+"1.1.avsc"] = op11
	}
	return mustLoad(t, files)
}

func orderValue() map[string]any {
	return map[string]any{
		"eventType": "ORDER.PLACED",
		"id":        "o-1",
		"note":      "gift",
		"lines":     []any{map[string]any{"sku": "A"}, map[string]any{"sku": "B"}},
		"attrs":     map[string]any{"color": map[string]any{"v": "red"}},
		"ship":      map[string]any{"city": "Berlin"},
	}
}

func wantReason(t *testing.T, err error, want Reason) *DecodeError {
	t.Helper()
	var de *DecodeError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v (%T), want *DecodeError", err, err)
	}
	if de.Reason != want {
		t.Fatalf("reason = %v, want %v (err %v)", de.Reason, want, err)
	}
	return de
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	set := orderSet(t, true)
	enc, dec := NewEncoder(set, Options{}), NewDecoder(set, Options{})
	msg, err := enc.Append(nil, "OrderPlaced", Version{1, 0}, orderValue())
	if err != nil {
		t.Fatal(err)
	}
	s10, _ := set.Get("OrderPlaced", Version{1, 0})
	if fp, _, _ := ParseHeader(msg); fp != s10.Fingerprint {
		t.Fatalf("header fingerprint %v, want %v", fp, s10.Fingerprint)
	}
	s, v, err := dec.Decode(msg)
	if err != nil {
		t.Fatal(err)
	}
	if s != s10 {
		t.Errorf("decoded with %s, want 1.0", s.Path)
	}
	if v["id"] != "o-1" || v["note"] != "gift" || v["ship"].(map[string]any)["city"] != "Berlin" {
		t.Errorf("value = %v", v)
	}
	// Writer 1.0 has no "qty": the exact writer schema is used, so the
	// field is simply absent (no reader-schema resolution in v1).
	if _, ok := v["qty"]; ok {
		t.Error("qty present in a 1.0 message")
	}
}

func TestAppendPrefixAndErrorKeepsDst(t *testing.T) {
	set := orderSet(t, false)
	enc := NewEncoder(set, Options{})
	prefix := []byte("keep")
	msg, err := enc.Append(prefix, "OrderPlaced", Version{1, 0}, orderValue())
	if err != nil || !bytes.HasPrefix(msg, prefix) {
		t.Fatalf("prefix lost: %q %v", msg, err)
	}
	bad := orderValue()
	delete(bad, "id") // required, no default: the library rejects it
	out, err := enc.Append(prefix, "OrderPlaced", Version{1, 0}, bad)
	if err == nil {
		t.Fatal("want error")
	}
	if !bytes.Equal(out, prefix) {
		t.Errorf("on error dst must be returned unchanged, got %q", out)
	}
}

func TestEncoderUnknownSchema(t *testing.T) {
	enc := NewEncoder(orderSet(t, false), Options{})
	for _, tc := range []struct {
		name string
		v    Version
	}{{"OrderPlaced", Version{1, 1}}, {"OrderPlaced", Version{2, 0}}, {"Nope", Version{1, 0}}} {
		_, err := enc.Append(nil, tc.name, tc.v, orderValue())
		var ee *EncodeError
		if !errors.Is(err, ErrUnknownSchema) || !errors.As(err, &ee) || ee.EventName != tc.name || ee.Version != tc.v {
			t.Errorf("%s %v: err = %v", tc.name, tc.v, err)
		}
	}
}

func TestEncoderRejectsUnknownKeys(t *testing.T) {
	// Pitfall: without this check a misspelled field silently becomes its
	// default on the wire.
	enc := NewEncoder(orderSet(t, false), Options{})
	tests := []struct {
		name   string
		mutate func(m map[string]any)
		where  string
	}{
		{"top level", func(m map[string]any) { m["nte"] = "typo" }, `"nte" in record com.ex.v1.OrderPlaced`},
		{"in array item", func(m map[string]any) { m["lines"] = []any{map[string]any{"sku": "A", "skew": 1}} }, `"skew" in record lines[0]`},
		{"in map value", func(m map[string]any) { m["attrs"] = map[string]any{"c": map[string]any{"v": "x", "w": 1}} }, `"w" in record attrs["c"]`},
		{"in union branch", func(m map[string]any) { m["ship"] = map[string]any{"city": "X", "zip": "1"} }, `"zip" in record ship`},
		{"several, sorted", func(m map[string]any) { m["b"], m["a"] = 1, 1 }, `"a", "b"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := orderValue()
			tt.mutate(v)
			_, err := enc.Append(nil, "OrderPlaced", Version{1, 0}, v)
			if !errors.Is(err, ErrUnknownField) {
				t.Fatalf("err = %v, want ErrUnknownField", err)
			}
			if !strings.Contains(err.Error(), tt.where) {
				t.Errorf("err %q does not mention %q", err, tt.where)
			}
		})
	}
}

func TestEventTypeField(t *testing.T) {
	set := orderSet(t, false)
	opts := Options{EventTypeField: "eventType"}
	enc, dec := NewEncoder(set, opts), NewDecoder(set, opts)

	// Encoder refuses a wrong event type (map value).
	v := orderValue()
	v["eventType"] = "ORDER.SHIPPED"
	if _, err := enc.Append(nil, "OrderPlaced", Version{1, 0}, v); !errors.Is(err, ErrEventTypeMismatch) {
		t.Fatalf("map value: err = %v", err)
	}
	// ...and for a struct value (checked by decoding its own output).
	type line struct {
		SKU string `avro:"sku"`
	}
	type ship struct {
		City string `avro:"city"`
	}
	type order struct {
		EventType string         `avro:"eventType"`
		ID        string         `avro:"id"`
		Note      *string        `avro:"note"`
		Lines     []line         `avro:"lines"`
		Attrs     map[string]any `avro:"attrs"`
		Ship      *ship          `avro:"ship"`
	}
	if _, err := enc.Append(nil, "OrderPlaced", Version{1, 0}, order{EventType: "WRONG", ID: "x", Attrs: map[string]any{}}); !errors.Is(err, ErrEventTypeMismatch) {
		t.Fatalf("struct value: err = %v", err)
	}
	if _, err := enc.Append(nil, "OrderPlaced", Version{1, 0}, order{EventType: "ORDER.PLACED", ID: "x", Attrs: map[string]any{}}); err != nil {
		t.Fatalf("struct value ok: %v", err)
	}

	// Decoder rejects a message whose field disagrees with its schema.
	plain := NewEncoder(set, Options{})
	msg, err := plain.Append(nil, "OrderPlaced", Version{1, 0}, v)
	if err != nil {
		t.Fatal(err)
	}
	de := wantReason(t, decodeErr(dec, msg), ReasonEventTypeMismatch)
	s, _ := set.Get("OrderPlaced", Version{1, 0})
	if de.Fingerprint != s.Fingerprint {
		t.Errorf("fingerprint in error = %v", de.Fingerprint)
	}
	// A field that is missing from the schema is also a mismatch.
	odd := NewDecoder(set, Options{EventTypeField: "kind"})
	ok, _ := plain.Append(nil, "OrderPlaced", Version{1, 0}, orderValue())
	wantReason(t, decodeErr(odd, ok), ReasonEventTypeMismatch)
}

func decodeErr(d *Decoder, msg []byte) error {
	_, _, err := d.Decode(msg)
	return err
}

func TestDecodeReasons(t *testing.T) {
	set := orderSet(t, false)
	enc, dec := NewEncoder(set, Options{}), NewDecoder(set, Options{})
	good, err := enc.Append(nil, "OrderPlaced", Version{1, 0}, orderValue())
	if err != nil {
		t.Fatal(err)
	}
	s10, _ := set.Get("OrderPlaced", Version{1, 0})
	body, _ := s10.avro.appendEncode(nil, orderValue())

	t.Run("empty (tombstone)", func(t *testing.T) {
		de := wantReason(t, decodeErr(dec, nil), ReasonNotSingleObject)
		if de.Fingerprint != 0 || !errors.Is(de, ErrNotSingleObject) {
			t.Errorf("de = %+v", de)
		}
	})
	t.Run("bare avro (no marker)", func(t *testing.T) {
		wantReason(t, decodeErr(dec, body), ReasonNotSingleObject)
	})
	t.Run("unknown fingerprint", func(t *testing.T) {
		msg := append(AppendHeader(nil, 0x1234), body...)
		de := wantReason(t, decodeErr(dec, msg), ReasonUnknownFingerprint)
		if de.Fingerprint != 0x1234 {
			t.Errorf("fingerprint = %v", de.Fingerprint)
		}
	})
	t.Run("truncated body", func(t *testing.T) {
		wantReason(t, decodeErr(dec, good[:len(good)-1]), ReasonDecodeFailed)
	})
	t.Run("header only", func(t *testing.T) {
		wantReason(t, decodeErr(dec, good[:HeaderLen]), ReasonDecodeFailed)
	})
	t.Run("trailing bytes", func(t *testing.T) {
		de := wantReason(t, decodeErr(dec, append(append([]byte{}, good...), 0x00)), ReasonTrailingBytes)
		if !strings.Contains(de.Error(), "1 trailing byte") {
			t.Errorf("message = %q", de.Error())
		}
	})
}

func TestProducerBeforeConsumer(t *testing.T) {
	// Pitfall: the producer ships 1.1 before the consumer has it. The
	// consumer must reject (unknown fingerprint), never mis-decode with 1.0.
	producer := NewEncoder(orderSet(t, true), Options{})
	consumer := NewDecoder(orderSet(t, false), Options{})
	v := orderValue()
	v["qty"] = int32(3)
	msg, err := producer.Append(nil, "OrderPlaced", Version{1, 1}, v)
	if err != nil {
		t.Fatal(err)
	}
	wantReason(t, decodeErr(consumer, msg), ReasonUnknownFingerprint)
}

func TestRetiredMajorMessage(t *testing.T) {
	// A late message from a retired major is rejected, never mis-decoded.
	old := NewEncoder(orderSet(t, false), Options{})
	msg, err := old.Append(nil, "OrderPlaced", Version{1, 0}, orderValue())
	if err != nil {
		t.Fatal(err)
	}
	v2 := strings.Replace(op10, "com.ex.v1", "com.ex.v2", 1)
	set := mustLoad(t, map[string]string{opPath + "1.retired": "", opPath + "2.0.avsc": v2})
	wantReason(t, decodeErr(NewDecoder(set, Options{}), msg), ReasonUnknownFingerprint)
}

func TestReasonStrings(t *testing.T) {
	want := map[Reason]string{
		ReasonNotSingleObject:    "not_single_object",
		ReasonUnknownFingerprint: "unknown_fingerprint",
		ReasonDecodeFailed:       "decode_failed",
		ReasonTrailingBytes:      "trailing_bytes",
		ReasonEventTypeMismatch:  "event_type_mismatch",
		Reason(0):                "unknown",
		Reason(99):               "unknown",
	}
	for r, s := range want {
		if r.String() != s {
			t.Errorf("Reason(%d).String() = %q, want %q", int(r), r.String(), s)
		}
	}
}

func TestDecodeErrorFormat(t *testing.T) {
	e := &DecodeError{Reason: ReasonUnknownFingerprint, Fingerprint: 0xab}
	if e.Error() != "avroschema: decode: unknown_fingerprint (fingerprint 00000000000000ab)" || e.Unwrap() != nil {
		t.Errorf("Error() = %q", e.Error())
	}
	cause := errors.New("boom")
	e = &DecodeError{Reason: ReasonDecodeFailed, Fingerprint: 1, Err: cause}
	if !errors.Is(e, cause) || !strings.HasSuffix(e.Error(), ": boom") {
		t.Errorf("wrapped: %q", e.Error())
	}
}

func TestNilSet(t *testing.T) {
	if _, err := NewEncoder(nil, Options{}).Append(nil, "X", Version{1, 0}, nil); !errors.Is(err, ErrUnknownSchema) {
		t.Errorf("encoder: %v", err)
	}
	msg := AppendHeader(nil, 1)
	wantReason(t, decodeErr(NewDecoder(nil, Options{}), msg), ReasonUnknownFingerprint)
	var s *Set
	if len(s.All()) != 0 {
		t.Error("nil set All")
	}
}

// allTypesSchema uses every Avro type and logical type (DESIGN.md Section 8).
const allTypesSchema = `{"type":"record","name":"AllTypes","namespace":"t.v1","eventType":"ALL","fields":[
 {"name":"n","type":"null"},
 {"name":"b","type":"boolean"},
 {"name":"i","type":"int"},
 {"name":"l","type":"long"},
 {"name":"f","type":"float"},
 {"name":"d","type":"double"},
 {"name":"by","type":"bytes"},
 {"name":"s","type":"string"},
 {"name":"e","type":{"type":"enum","name":"Color","symbols":["RED","GREEN"]}},
 {"name":"fx","type":{"type":"fixed","name":"F4","size":4}},
 {"name":"arr","type":{"type":"array","items":"int"}},
 {"name":"m","type":{"type":"map","values":"string"}},
 {"name":"rec","type":{"type":"record","name":"Inner","fields":[{"name":"x","type":"int"}]}},
 {"name":"u","type":["null","string","Inner"]},
 {"name":"dec","type":{"type":"bytes","logicalType":"decimal","precision":10,"scale":2}},
 {"name":"decf","type":{"type":"fixed","name":"D8","size":8,"logicalType":"decimal","precision":10,"scale":2}},
 {"name":"uuid","type":{"type":"string","logicalType":"uuid"}},
 {"name":"uuidf","type":{"type":"fixed","name":"U16","size":16,"logicalType":"uuid"}},
 {"name":"date","type":{"type":"int","logicalType":"date"}},
 {"name":"tms","type":{"type":"int","logicalType":"time-millis"}},
 {"name":"tus","type":{"type":"long","logicalType":"time-micros"}},
 {"name":"tsms","type":{"type":"long","logicalType":"timestamp-millis"}},
 {"name":"tsus","type":{"type":"long","logicalType":"timestamp-micros"}},
 {"name":"tsns","type":{"type":"long","logicalType":"timestamp-nanos"}},
 {"name":"ltms","type":{"type":"long","logicalType":"local-timestamp-millis"}},
 {"name":"ltus","type":{"type":"long","logicalType":"local-timestamp-micros"}},
 {"name":"ltns","type":{"type":"long","logicalType":"local-timestamp-nanos"}},
 {"name":"dur","type":{"type":"fixed","name":"Dur","size":12,"logicalType":"duration"}},
 {"name":"next","type":["null","AllTypes"],"default":null}]}`

func TestAllTypesRoundTrip(t *testing.T) {
	set := mustLoad(t, map[string]string{"t/AllTypes/AllTypes-1.0.avsc": allTypesSchema})
	enc, dec := NewEncoder(set, Options{}), NewDecoder(set, Options{})
	ts := time.Date(2026, 11, 28, 10, 11, 12, 123456789, time.UTC)
	in := map[string]any{
		"n": nil, "b": true, "i": int32(-7), "l": int64(1) << 40, "f": float32(1.5), "d": 2.25,
		"by": []byte{0, 1}, "s": "héllo", "e": "GREEN", "fx": []byte{1, 2, 3, 4},
		"arr": []any{int32(1)}, "m": map[string]any{"k": "v"}, "rec": map[string]any{"x": int32(3)},
		"u": map[string]any{"x": int32(4)}, "dec": big.NewRat(12345, 100), "decf": big.NewRat(-1, 4),
		"uuid": "123e4567-e89b-12d3-a456-426614174000", "uuidf": [16]byte{1, 2},
		"date": ts, "tms": 3 * time.Second, "tus": 3 * time.Microsecond,
		"tsms": ts, "tsus": ts, "tsns": ts, "ltms": ts, "ltus": ts, "ltns": ts,
		"dur": [12]byte{1}, "next": nil,
	}
	msg, err := enc.Append(nil, "AllTypes", Version{1, 0}, in)
	if err != nil {
		t.Fatal(err)
	}
	_, out, err := dec.Decode(msg)
	if err != nil {
		t.Fatal(err)
	}
	// Every decoded value has the Go type DESIGN.md Section 8 documents.
	want := map[string]string{
		"n": classNil, "b": classBool, "i": classInt32, "l": classInt64, "f": classFloat32, "d": classFloat64,
		"by": classBytes, "s": classString, "e": classString, "fx": classBytes, "arr": classArray, "m": classMap,
		"rec": classMap, "u": classMap, "dec": classRat, "decf": classRat, "uuid": classString, "uuidf": classUUIDFix,
		"date": classTime, "tms": classDuration, "tus": classDuration, "tsms": classTime, "tsus": classTime,
		"tsns": classTime, "ltms": classTime, "ltus": classTime, "ltns": classTime, "dur": classAvroDur, "next": classNil,
	}
	for k, w := range want {
		if got := fmt.Sprintf("%T", out[k]); got != w {
			t.Errorf("%s decodes as %s, want %s", k, got, w)
		}
	}
	// Re-encoding the decoded value gives identical bytes.
	again, err := enc.Append(nil, "AllTypes", Version{1, 0}, out)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	if !bytes.Equal(again, msg) {
		t.Error("re-encode of decoded value differs")
	}
}

func TestConcurrentEncodeDecode(t *testing.T) {
	set := orderSet(t, true)
	enc, dec := NewEncoder(set, Options{EventTypeField: "eventType"}), NewDecoder(set, Options{EventTypeField: "eventType"})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 0, 256)
			for i := 0; i < 500; i++ {
				msg, err := enc.Append(buf[:0], "OrderPlaced", Version{1, i % 2}, orderValue())
				if err != nil {
					t.Error(err)
					return
				}
				if _, _, err := dec.Decode(msg); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func FuzzDecode(f *testing.F) {
	set := orderSet(f, true)
	enc := NewEncoder(set, Options{})
	good, err := enc.Append(nil, "OrderPlaced", Version{1, 1}, orderValue())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add(good[:HeaderLen])
	f.Add([]byte{})
	f.Add(append(append([]byte{}, good[:HeaderLen]...), 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f))
	dec := NewDecoder(set, Options{EventTypeField: "eventType"})
	f.Fuzz(func(t *testing.T, msg []byte) {
		s, v, err := dec.Decode(msg)
		if err != nil {
			var de *DecodeError
			if !errors.As(err, &de) || s != nil || v != nil {
				t.Fatalf("bad error contract: %v %v %v", s, v, err)
			}
			return
		}
		if s == nil || v == nil {
			t.Fatal("success without schema or value")
		}
	})
}

func BenchmarkEncodeSOE(b *testing.B) {
	set := orderSet(b, false)
	enc := NewEncoder(set, Options{})
	v := orderValue()
	buf := make([]byte, 0, 256)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := enc.Append(buf[:0], "OrderPlaced", Version{1, 0}, v); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodePlainAvro(b *testing.B) {
	set := orderSet(b, false)
	s, _ := set.Get("OrderPlaced", Version{1, 0})
	v := orderValue()
	buf := make([]byte, 0, 256)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.avro.appendEncode(buf[:0], v); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeSOE(b *testing.B) {
	set := orderSet(b, false)
	msg, _ := NewEncoder(set, Options{}).Append(nil, "OrderPlaced", Version{1, 0}, orderValue())
	dec := NewDecoder(set, Options{})
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := dec.Decode(msg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodePlainAvro(b *testing.B) {
	set := orderSet(b, false)
	s, _ := set.Get("OrderPlaced", Version{1, 0})
	body, _ := s.avro.appendEncode(nil, orderValue())
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := s.avro.decode(body); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoad1000(b *testing.B) {
	m := fstest.MapFS{}
	for i := 0; i < 500; i++ {
		name := fmt.Sprintf("Event%d", i)
		for minor := 0; minor < 2; minor++ {
			fields := `[{"name":"id","type":"string"}`
			if minor == 1 {
				fields += `,{"name":"n","type":"int","default":0}`
			}
			fields += "]"
			body := fmt.Sprintf(`{"type":"record","name":%q,"namespace":"com.ex.v1","eventType":"E.%d","fields":%s}`, name, i, fields)
			m[fmt.Sprintf("p/%s/%s-1.%d.avsc", name, name, minor)] = &fstest.MapFile{Data: []byte(body)}
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Load(m, Config{}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAppendSchema(t *testing.T) {
	set := orderSet(t, true)
	enc := NewEncoder(set, Options{})
	s, _ := set.Get("OrderPlaced", Version{1, 1})

	want, err := enc.Append(nil, "OrderPlaced", Version{1, 1}, orderValue())
	if err != nil {
		t.Fatal(err)
	}
	got, err := enc.AppendSchema([]byte("pre"), s, orderValue())
	if err != nil || !bytes.Equal(got, append([]byte("pre"), want...)) {
		t.Fatalf("AppendSchema = %x, %v; want Append's bytes after the prefix", got, err)
	}

	// Same checks as Append: a misspelled field is rejected, dst unchanged.
	v := orderValue()
	v["nte"] = "x"
	dst := []byte("pre")
	if out, err := enc.AppendSchema(dst, s, v); !errors.Is(err, ErrUnknownField) || !bytes.Equal(out, dst) {
		t.Fatalf("misspelled field: %q, %v", out, err)
	}

	// Only schemas of the encoder's own Set: a loose ParseSchema result has
	// not passed the load rules, and a schema of another Set may be unknown
	// to consumers.
	loose, err := ParseSchema([]byte(op11), Config{})
	if err != nil {
		t.Fatal(err)
	}
	other, _ := orderSet(t, true).Get("OrderPlaced", Version{1, 1})
	for name, sc := range map[string]*Schema{"nil": nil, "hand-built": {EventName: "OrderPlaced"}, "ParseSchema": loose, "other Set": other} {
		if _, err := enc.AppendSchema(nil, sc, orderValue()); !errors.Is(err, ErrUnknownSchema) {
			t.Errorf("%s: %v, want ErrUnknownSchema", name, err)
		}
	}
}

func ExampleEncoder_AppendSchema() {
	set, _ := Load(fstest.MapFS{opPath + "1.0.avsc": {Data: []byte(op10)}}, Config{})

	// At startup: resolve the pinned version once; a typo fails here.
	v, err := ParseVersion("1.0") // e.g. from config
	if err != nil {
		panic(err)
	}
	orderPlaced, ok := set.Get("OrderPlaced", v)
	if !ok {
		panic("OrderPlaced " + v.String() + " not in schema bundle")
	}

	// Per message:
	enc := NewEncoder(set, Options{})
	msg, err := enc.AppendSchema(nil, orderPlaced, map[string]any{"eventType": "ORDER.PLACED", "id": "o-1"})
	fmt.Println(len(msg) > HeaderLen, err)
	// Output: true <nil>
}

func TestEncodeErrorWithoutSchema(t *testing.T) {
	_, err := NewEncoder(orderSet(t, false), Options{}).AppendSchema(nil, nil, orderValue())
	if err == nil || err.Error() != "avroschema: encode: avroschema: unknown event name or version" {
		t.Fatalf("got %v", err)
	}
}
