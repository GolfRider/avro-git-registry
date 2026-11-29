package avroschema

import (
	"bufio"
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// libraryAppendSingleObject returns the Avro library's own single-object
// encoding of v. Test-only: production code builds headers in header.go.
func libraryAppendSingleObject(t *testing.T, a *avroSchema, dst []byte, v any) []byte {
	t.Helper()
	out, err := a.s.AppendSingleObject(dst, v)
	if err != nil {
		t.Fatalf("library AppendSingleObject: %v", err)
	}
	return out
}

const orderPlacedSchema = `{
  "type": "record",
  "name": "OrderPlaced",
  "namespace": "com.example.orders.v1",
  "eventType": "ORDER.PLACED",
  "doc": "top doc",
  "fields": [
    {"name": "orderId", "type": "string", "doc": "id"},
    {"name": "qty", "type": "int"},
    {"name": "total", "type": "long"},
    {"name": "ts", "type": {"type": "long", "logicalType": "timestamp-millis"}},
    {"name": "note", "type": ["null", "string"], "default": null, "aliases": ["n"]}
  ]
}`

func mustParseSchema(t *testing.T, raw string) *avroSchema {
	t.Helper()
	a, err := parseSchema([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestHeaderMatchesLibrary proves the byte order: our header equals the
// library's own single-object header for the same schema.
func TestHeaderMatchesLibrary(t *testing.T) {
	a := mustParseSchema(t, orderPlacedSchema)
	if a.fingerprint() != goldenFP {
		t.Fatalf("fingerprint = %v, want %v", a.fingerprint(), goldenFP)
	}
	value := map[string]any{"orderId": "o1", "qty": int32(1), "total": int64(2), "ts": time.UnixMilli(5).UTC(), "note": nil}
	lib := libraryAppendSingleObject(t, a, nil, value)
	ours := AppendHeader(nil, a.fingerprint())
	if !bytes.Equal(lib[:HeaderLen], ours) {
		t.Fatalf("header mismatch:\nlibrary %x\nours    %x", lib[:HeaderLen], ours)
	}
	fp, _, err := ParseHeader(lib)
	if err != nil || fp != a.fingerprint() {
		t.Fatalf("ParseHeader(library message) = %v, %v", fp, err)
	}
}

func TestParseSchemaError(t *testing.T) {
	for _, raw := range []string{``, `{`, `{"type":"nope"}`} {
		if _, err := parseSchema([]byte(raw)); err == nil {
			t.Errorf("parseSchema(%q): expected error", raw)
		}
	}
}

// apacheVector is one case of Apache Avro's schema-tests.txt.
type apacheVector struct {
	id, input, canonical string
	fingerprint          *int64 // signed Java long; nil if the case has none
}

// readApacheVectors parses testdata/apache-avro/schema-tests.txt. A case
// starts with "// NNN". Values are "<<KEY value" on one line, or a heredoc:
// "<<KEY" alone, then lines up to a line that is exactly "KEY".
func readApacheVectors(t *testing.T) []apacheVector {
	t.Helper()
	f, err := os.Open("../testdata/apache-avro/schema-tests.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var (
		cases      []apacheVector
		heredocKey string
		heredoc    []string
	)
	set := func(key, val string) {
		if len(cases) == 0 {
			t.Fatalf("value %q before first case", key)
		}
		c := &cases[len(cases)-1]
		switch key {
		case "INPUT":
			c.input = val
		case "canonical":
			c.canonical = val
		case "fingerprint":
			n, err := strconv.ParseInt(val, 10, 64) // signed: never parse as unsigned
			if err != nil {
				t.Fatalf("case %s: fingerprint: %v", c.id, err)
			}
			c.fingerprint = &n
		default:
			t.Fatalf("case %s: unknown key %q", c.id, key)
		}
	}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if heredocKey != "" {
			if line == heredocKey {
				set(heredocKey, strings.Join(heredoc, "\n"))
				heredocKey, heredoc = "", nil
			} else {
				heredoc = append(heredoc, line)
			}
			continue
		}
		switch {
		case isCaseHeader(line):
			cases = append(cases, apacheVector{id: line[3:]})
		case strings.HasPrefix(line, "<<"):
			key, val, ok := strings.Cut(line[2:], " ")
			if !ok {
				heredocKey = key
				continue
			}
			set(key, val)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if heredocKey != "" {
		t.Fatalf("unterminated heredoc %q", heredocKey)
	}
	return cases
}

func isCaseHeader(line string) bool {
	if len(line) != 6 || !strings.HasPrefix(line, "// ") {
		return false
	}
	for _, c := range line[3:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// TestApacheVectors asserts our PCF bytes and fingerprints match Apache
// Avro's official normalization vectors for every case.
func TestApacheVectors(t *testing.T) {
	// Cases the library cannot parse would be listed here with a reason.
	// Phase 0 found none.
	knownSkips := map[string]string{}

	cases := readApacheVectors(t)
	if len(cases) != 34 {
		t.Fatalf("read %d cases, want 34 (file changed?)", len(cases))
	}
	withFP := 0
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			if reason, ok := knownSkips[c.id]; ok {
				t.Skip(reason)
			}
			if c.input == "" || c.canonical == "" {
				t.Fatalf("case %s: missing INPUT or canonical", c.id)
			}
			a, err := parseSchema([]byte(c.input))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := string(a.canonical()); got != c.canonical {
				t.Errorf("PCF\n got %s\nwant %s", got, c.canonical)
			}
			if c.fingerprint != nil {
				want := Fingerprint(uint64(*c.fingerprint))
				if got := a.fingerprint(); got != want {
					t.Errorf("fingerprint = %v, want %v", got, want)
				}
			}
		})
		if c.fingerprint != nil {
			withFP++
		}
	}
	if withFP != 26 {
		t.Errorf("cases with fingerprint = %d, want 26", withFP)
	}
}
