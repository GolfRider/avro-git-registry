# Notes: findings, numbers, surprises

## Phase 0 (spike), 2026-11-28

### Environment
- Go 1.27.3 darwin/arm64, Apple M4 Pro.
- Avro library: **`github.com/twmb/avro` v1.10.0** (latest release, published
  2026-11-26; earlier I read v1.8.0, and all signatures below are the same in both).
  It has one transitive dependency: `github.com/klauspost/compress` (used only by its
  `ocf` subpackage, which we do not import).
- The spike was a throwaway Go module outside the repo, not committed. It ran with
  `go test -race`, and gofmt/vet were clean. The evidence below is copied from its output.

### Findings

**A1. Parse:** `avro.Parse(schema string, opts ...SchemaOpt) (*Schema, error)`.
- Strict names by default. It rejects a bad name, a bad default, an unknown type,
  a duplicate field, invalid JSON and empty input.
- Parse errors are **untyped** (`*errors.errorString` / `*fmt.wrapError`, never
  `*avro.SemanticError`). Our code wraps the message in an L3 `Violation` and must not
  branch on error type.
- Custom attributes survive: `Root().Props == {"eventType":"ORDER.PLACED"}`.
- **Surprise: union defaults are lenient.** `["null","string"]` with `"default":"x"` is
  accepted, and so is `["int","string"]` with `"default":"x"`. The library picks the
  *first branch that accepts* the value, and encodes a missing field as branch 1
  (`02 02 78`). The Avro spec has always said a union default matches the *first*
  branch, and other implementations may reject such a file or read it differently.
  So "validity enforced by the parser" (C5) is **weaker than the spec assumes**. See S9.

**A2. PCF:** `(*Schema).Canonical() []byte`.
- Output for the §3-style example:
  `{"name":"com.example.orders.v1.OrderPlaced","type":"record","fields":[{"name":"orderId","type":"string"},…,{"name":"ts","type":"long"},{"name":"note","type":["null","string"]}]}`
- doc, aliases, defaults, logicalType and `eventType` are all stripped (verified: changing
  them gives byte-identical PCF). This confirms the L9 pitfalls in §10.
- Name references come out as full names. `"E"` and `"n.v1.E"` give identical PCF.

**A3. Rabin byte order:** `avro.NewRabin() hash.Hash64`.
- `Sum64() = 0x147736bd7384329a`
- `Sum()` = `14 77 36 bd 73 84 32 9a` (**big-endian**)
- `(*Schema).Fingerprint(NewRabin())` = `Sum()`, so it is **also big-endian**.
- SOE header from `AppendSingleObject` = `c3 01 9a 32 84 73 bd 36 77 14`, which is
  `LittleEndian.PutUint64(Sum64())`.

  This confirms §7: compute `Sum64()` and write it little-endian. Never put
  `Sum()` or `Fingerprint()` bytes on the wire.

**A4. SOE helpers:** `AppendSingleObject(dst, v)` really appends to `dst`.
- `SingleObjectFingerprint(data) ([8]byte, rest, error)` returns raw LE bytes.
- Errors are untyped strings, for input that is too short (fewer than 10 bytes, including empty) and for bad magic.
- `DecodeSingleObject` with a different schema gives "fingerprint mismatch".
- We do not need these in production, because `header.go` does it with stdlib. We use
  `AppendSingleObject` only in the Phase 1 byte-order test.

**A5. Decode remainder:** `(*Schema).Decode(src, v any) (rest []byte, error)`.
- body + `ff` gives `rest = [ff]`, `err = nil`. So `ReasonTrailingBytes` is
  `len(rest) > 0`.
- Every truncation of a valid body gives an error. The last-byte truncation gives
  `*avro.SemanticError` wrapping `*avro.ShortBufferError`.

**A6. Generic decode shape:** decoding into `*any` (or `*map[string]any`) gives
`map[string]any`.
- Types: `string`→`string`, `int`→`int32`, `long`→`int64`,
  `timestamp-millis`→`time.Time` (UTC), and a union gives the **bare branch value** (no
  `TaggedUnions()` option). This matches §8.
- Encode is liberal: a plain Go `int` is accepted for `int`/`long`, a missing key that has a
  default is filled in, and a missing key with no default is an error.
- **Surprise: unknown map keys are silently ignored on encode.** A producer typo
  (`"nte"` instead of `"note"`) silently writes the default. See S10.

**A7. Named-type introspection:** `(*Schema).Root() *SchemaNode`.
- I walked fields, items, values and union branches, and collected `record/enum/fixed`
  definitions: `[com.ex.v1.Address com.ex.v1.Id com.ex.v1.Outer other.ns.Kind]`.
  The `Namespace` of a *definition* is resolved, including inheritance and explicit
  overrides.
- **Reference nodes are NOT resolved.** They show the name as written, for example
  `Type:"Address", Namespace:""`. The wrapper must resolve them with Avro's rule
  (a name with no dot takes the enclosing namespace). Otherwise `"Address"` and
  `"com.ex.v1.Address"` compare as different (this affects S4).
- `SchemaField` gives us `Default` (typed: `int64(9007199254740993)` exact, no float
  loss), `HasDefault`, `Order`, `Aliases`, `Doc`, `Props`.
- A field-level `logicalType` (written next to `"type":"long"` rather than inside it)
  shows up in **field `Props`**, not in `Type.LogicalType`.
- `SchemaNode.Schema()` can turn a subtree back into a standalone schema.
- `Root()` **contains `panic(...)`** (if the stored JSON fails to re-parse, which is in
  theory unreachable). It re-parses on every call, so we call it once at load, inside
  `recover`.

**A8. CheckCompatibility order:** `CheckCompatibility(writer, reader *Schema) error`.
**Writer comes first.**
- Proof: v0 `{a}` and v1 `{a, b:int}` with no default.
  - `CheckCompatibility(v0, v1)` gives an error: "reader field has no default and is missing from writer".
  - `CheckCompatibility(v1, v0)` gives `nil`.
- The error is `*avro.CompatibilityError{Path:"b", ReaderType:"int", WriterType:"", Detail:…}`.
- With a default, both directions give `nil`.
- A record rename is an error. A **namespace-only change passes**: the check compares
  short names, like Java. So C7 cannot stand in for C1, and C1 has to stay our own check.
- hamba/avro (the fallback) puts *reader* first. The wrapper names its parameters
  `(writer, reader)`, and a test pins the direction.

**A9. Robustness:** hostile input in a 0–12 byte buffer, for string, bytes, array,
array-of-null, map and map-of-null. The inputs were a huge count, a huge negative
block count, an over-long varint, and empty input.
- Every case returns an error in under 15µs with **no panic and no large allocation**.
- The library checks the declared count against the remaining buffer ("array block
  count … exceeds remaining buffer length 0 (min 1 byte/item)"). It caps zero-byte
  items at 4096 and rejects negative lengths and varint overflow.
- Conclusion: **we need no size limit of our own for v1.** A Kafka message is
  already size-capped, and every allocation is bounded by the input length. Phase 4
  fuzzing re-checks this.
- Concurrency: 16 goroutines × 200 times `AppendSingleObject` + `DecodeSingleObject` + `Root()`
  on one `*Schema` passed under `-race`.

**Golden vectors:** Apache Avro `share/test/data/schema-tests.txt` at
commit `a3355d08` (the file was last changed upstream on 2019-06-20).
- 34 cases, 26 with fingerprints.
- **All 34 parse. PCF matched in 34/34 and fingerprint in 26/26** (signed decimal
  converted with `uint64(int64(v))`). There were no known skips.
- Case 029 contains a commented-out `<<INPUT` line upstream. The parser only
  recognizes lines that *start* with `<<`, so it ignores that line.
- Parser note: heredoc values (`<<INPUT` then lines up to `INPUT`) occur for cases 026
  and 033.
- The file goes in `testdata/apache-avro/` with a README that records the source.

**All types:** one schema with every Avro type and logical type round-trips.
- Covered: null, boolean, int, long, float, double, bytes, string, enum, fixed,
  array, map, nested record, recursive record, unions, decimal on bytes and on
  fixed, uuid, date, time-millis/micros, timestamp-millis/micros/nanos,
  local-timestamp-millis/micros, duration.
- Decoded Go types are listed in DESIGN.md §8.
- Re-encoding the decoded value gives identical bytes.
- **Gap found:** bare union values lose the branch when two branches decode to
  the same Go type. For `[A, B]` (two records), branch B decodes to a map
  that re-encodes as A. This is resolved by L14 (ambiguous unions are rejected).

### Design changes made as a result (now in DESIGN.md)

- **L13:** a union default must match the first branch (from A1).
- **L14:** no ambiguous unions (from the all-types probe).
- **Encoder rejects unknown record keys** (from A6).
- **C3/C4/L7 normalization:** full names, `doc` dropped everywhere, exact numbers (from A7).
- **L8:** EventName is unique across the repo.
- **L10:** majors start at 1 and are contiguous; retired majors get a `.retired` marker; at most 2 live majors.
- **L12:** stray files are violations.
- **§14:** cross-language contract, bundle distribution, operations, lifecycle.
- **Robustness:** no extra size limit is needed (from A9).

### Proposed `avroschema/avro.go` wrapper (for agreement)

No `avro.*` type leaks out of `avro.go`. Other files see only these unexported
identifiers:

```go
type avroSchema struct {
	s    *avro.Schema
	info schemaInfo // built once at parse time from Root(), under recover
}

func parseSchema(raw []byte) (*avroSchema, error)                       // avro.Parse + inspect; errors wrapped
func (a *avroSchema) canonical() []byte                                  // Canonical()
func (a *avroSchema) fingerprint() Fingerprint                           // NewRabin + Write(PCF) + Sum64, never Sum
func (a *avroSchema) appendEncode(dst []byte, v any) ([]byte, error)     // AppendEncode
func (a *avroSchema) decode(body []byte) (map[string]any, []byte, error) // Decode into *map[string]any; returns rest
func checkCompat(writer, reader *avroSchema) error                       // CheckCompatibility(writer, reader)

// schemaInfo is plain data derived from Root(); it holds no avro types.
type schemaInfo struct {
	fullName   string                // record full name (L4, C1)
	props      map[string]any        // top-level custom attributes (L6, C6)
	fields     []fieldInfo           // top-level fields in order (C2, C3, C5, L7)
	namedTypes map[string]namedInfo  // full name → definition (C4, encoder key check)
	unions     []unionInfo           // every union anywhere in the schema (L13, L14)
}
type fieldInfo struct {
	name       string
	hasDefault bool
	normalized []byte // normalized field JSON (DESIGN §6)
}
type namedInfo struct {
	kind       string   // record | enum | fixed
	fieldNames []string // records only (encoder unknown-key check)
	normalized []byte
}
type unionInfo struct {
	path        string   // e.g. "addr.kind", for violation messages
	branchKinds []string // Go-type class per branch (L14)
	defaultOK   bool     // default valid for the first branch, or no default (L13)
}
```

Test-only (`avro_test.go`): `libraryAppendSingleObject(a, dst, v)` wraps
`AppendSingleObject` for the Phase 1 byte-order test.

The non-trivial part is building `schemaInfo`: walking `Root()`, resolving
reference names to full names, and normalizing. It lives in `avro.go`
because it reads library types. Each output field is tested by the phase that
first uses it.

## Phases 1–4: implementation notes, 2026-11-28

### More library behavior found while building
- **Avro's own union rule:** the parser rejects two *unnamed* branches of the
  same type (two arrays, `long` + `timestamp-millis`) as L3. L14 adds only the
  cases Avro allows: two named types with the same Go type, enum + string,
  fixed + bytes, record + map, and logical types on different base types
  (`date` on int vs. timestamps on long).
- **`"NaN"` as a union default:** rejected by the library at parse, though it
  is accepted for a plain `double`. This is stricter than L13, so it is safe.
- **Tagged-union JSON:** `DecodeJSON(..., TaggedUnions())` keeps the union tag
  in the Go value. The test-only `decodeAvroJSON` wrapper re-encodes once to get
  bare values.
- **Logical types:** the decoded Go types are pinned by
  `TestClassesMatchLibrary` (`uuid` on fixed(16) gives `[16]uint8`, duration gives
  `avro.Duration`). A library upgrade that changes them fails the test.

### Benchmarks (Apple M4 Pro, Go 1.27.3, twmb/avro v1.10.0)
Small record: 6 fields, including an array of records, a map of records and a
nullable record.

| Benchmark | ns/op | B/op | allocs/op |
|---|---|---|---|
| Encode, SOE (our Encoder) | 868 | 48 | 3 |
| Encode, plain Avro | 497 | 48 | 3 |
| Decode, SOE (our Decoder) | 1301 | 2276 | 25 |
| Decode, plain Avro | 1297 | 2276 | 25 |
| Load 1,000 schemas (500 events × 2 minors) | 21.7 ms | 17.8 MB | 213k |

- **Header overhead:** 10 bytes per message.
- **Decode cost** of the header and lookup is negligible.
- **Encode extra (~370 ns)** is the unknown-key check, which walks the value's
  maps. An allocation-free fast path runs first; the precise, path-building
  check runs only when a stray key exists. It was 1647 ns before that
  optimization.

## Phase 6: Kafka demo, 2026-11-28

- franz-go v1.22.3 and Redpanda v25.1.9, in the separate `examples` module
  (`replace` to the parent). The library module still has only twmb/avro.
- **Surprise: `Close` hangs with `BlockRebalanceOnPoll`.** If the consume loop
  returns between a poll and `AllowRebalance` (for example, on context
  timeout), `Close` waits forever to leave the group. Fix:
  `CloseAllowingRebalance`. The integration test's "restart" step covers it.
- `go build ./...` in `examples/` fails with "build output kafka already
  exists" (a single main package named like its directory). CI uses
  `go build -o /dev/null ./...`.
- `embed` cannot reach `../schema-repo`, so `examples/kafka/schemas` is a
  copy. `TestSchemasMatchKit` fails if the copies drift.
- The end-to-end run (7 messages, DLQ contents byte for byte, restart sees
  nothing new) takes about 5.5 s on a laptop.

## Java interoperability, 2026-11-29

- Plain Apache Avro 1.12.2 for Java (`BinaryMessageEncoder` /
  `BinaryMessageDecoder`, `SchemaNormalization`, `JsonDecoder`) matches all
  5 vectors: canonical form, fingerprint, encoded bytes and decoded value.
- Negative check: changing one byte of a vector's `message_hex` makes both the
  encode and decode checks fail (exit 1).
- No build tool: `java File.java` with 5 jars downloaded from Maven Central and
  pinned by SHA-256. The Jackson and SLF4J jars match Central's published
  SHA-256 files; Central publishes only SHA-1 for the Avro jar, and that
  matched. `-Dslf4j.internal.verbosity=ERROR` hides SLF4J's "no providers"
  warning.
