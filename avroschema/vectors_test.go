package avroschema

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the computed fields of testdata/vectors/*.json")

// vectorFile is one cross-language test vector (DESIGN.md Sections 10, 14).
// description, schema and value are written by hand; the other fields are
// computed (go test ./avroschema -run TestCrossLanguageVectors -update).
type vectorFile struct {
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	Value       json.RawMessage `json:"value"` // Avro JSON encoding (tagged unions)

	Canonical       string `json:"canonical,omitempty"`        // Parsing Canonical Form
	Fingerprint     string `json:"fingerprint,omitempty"`      // CRC-64-AVRO as 16 hex digits of the number
	FingerprintLong string `json:"fingerprint_long,omitempty"` // same number as a signed 64-bit decimal (Java long)
	MessageHex      string `json:"message_hex,omitempty"`      // full SOE message: C3 01 + LE fingerprint + body
}

func TestCrossLanguageVectors(t *testing.T) {
	paths, err := filepath.Glob("../testdata/vectors/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no vectors found: %v", err)
	}
	for _, p := range paths {
		t.Run(filepath.Base(p), func(t *testing.T) {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var vf vectorFile
			if err := json.Unmarshal(raw, &vf); err != nil {
				t.Fatal(err)
			}
			s, err := ParseSchema(vf.Schema, Config{})
			if err != nil {
				t.Fatal(err)
			}
			native, err := s.avro.decodeAvroJSON(vf.Value)
			if err != nil {
				t.Fatalf("value is not valid Avro JSON for the schema: %v", err)
			}
			if err := s.avro.checkKeys(native); err != nil {
				t.Fatalf("value has unknown fields: %v", err)
			}
			msg, err := s.avro.appendEncode(AppendHeader(nil, s.Fingerprint), native)
			if err != nil {
				t.Fatal(err)
			}

			got := vectorFile{
				Description:     vf.Description,
				Schema:          vf.Schema,
				Value:           vf.Value,
				Canonical:       string(s.Canonical),
				Fingerprint:     s.Fingerprint.String(),
				FingerprintLong: strconv.FormatInt(int64(s.Fingerprint), 10),
				MessageHex:      hex.EncodeToString(msg),
			}
			if *update {
				out, err := json.MarshalIndent(got, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, append(out, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if vf.Canonical != got.Canonical || vf.Fingerprint != got.Fingerprint ||
				vf.FingerprintLong != got.FingerprintLong || vf.MessageHex != got.MessageHex {
				t.Fatalf("vector mismatch (run with -update only if the change is intended):\n got %+v\nwant %+v", got, vf)
			}

			// Decode direction: the committed bytes decode to the same value.
			wire, err := hex.DecodeString(vf.MessageHex)
			if err != nil {
				t.Fatal(err)
			}
			fp, body, err := ParseHeader(wire)
			if err != nil || fp != s.Fingerprint {
				t.Fatalf("header: %v %v", fp, err)
			}
			decoded, rest, err := s.avro.decode(body)
			if err != nil || len(rest) != 0 {
				t.Fatalf("decode: %v rest=%d", err, len(rest))
			}
			back, err := s.avro.encodeAvroJSON(decoded)
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(t, back, vf.Value) {
				t.Errorf("decoded value differs:\n got %s\nwant %s", back, vf.Value)
			}
		})
	}
}

// jsonEqual compares two JSON documents semantically (numbers exactly).
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	parse := func(x []byte) any {
		d := json.NewDecoder(bytes.NewReader(x))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatalf("invalid JSON %s: %v", x, err)
		}
		return v
	}
	return reflect.DeepEqual(parse(a), parse(b))
}
