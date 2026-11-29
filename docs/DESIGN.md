# Design: Registry-less Avro Schema Enforcement (Go)

Status: draft v1. This file is the source of truth for the implementation.
If code and this spec disagree, stop and ask the author before changing either.

---

## 1. Purpose

A Go library and CLI that give strict, versioned Avro schemas for events on
Kafka (or any log/queue) **without a central schema registry**.

The library is **transport-agnostic**: it encodes values to `[]byte` and
decodes `[]byte`. It never imports a messaging client. Kafka (Redpanda as the
broker) is used only in the example.

- Git is the registry: schemas are `.avsc` files in one repository; a merged
  PR "registers" a version; every version is its own file.
- The schema id travels in every message: Avro single-object encoding (SOE),
  `C3 01` + 8-byte little-endian CRC-64-AVRO fingerprint of the schema's
  Parsing Canonical Form (PCF) + Avro binary body.
- Consumers load all versions at startup, index them by fingerprint, and
  decode each record with the exact writer schema.
- Strict checks at load time (CI and consumer startup) and typed rejection
  reasons at run time (for a DLQ).

### Goals
- Correct by construction: a record is never silently decoded with the wrong
  schema.
- One simple evolution rule (Section 6): within a major version, append only.
- Small, dependency-light core. Safe for concurrent use. Never panics on
  untrusted input.
- Clear, aggregated errors that CI can show to a developer.
- Transport-agnostic: works the same over Kafka, NATS, a queue, or a file.

### Non-goals
- No registry service, no network calls, no schema fetching at run time.
- No code generation, no UI, no Avro JSON encoding, no Confluent wire format
  (could be added later behind a separate package).
- No metrics library dependency in core (callers count rejection reasons).
- Message values only; Kafka keys are out of scope.
- The fingerprint lives in the payload, not in Kafka headers, so it works
  with any transport and survives tools that drop headers.
- Migrating existing bare-Avro producers is documented in the README, not
  automated.

---

## 2. Terms and invariants

| Term | Meaning |
|---|---|
| Schema root | Directory containing all schema files (an `fs.FS`) |
| Producer | Top-level directory under the root; owns its events |
| EventName | Avro record name; also the directory and file prefix |
| Version | `major.minor`; both non-negative integers, no leading zeros |
| Fingerprint | CRC-64-AVRO (Rabin) of the schema's PCF, as a `uint64` |
| eventType | Custom schema attribute naming the event, e.g. `"ORDER.PLACED"` |

Invariants the library guarantees after a successful load:

1. Every file matches the path pattern and naming rules (Section 5).
2. Every fingerprint is unique across the whole set.
3. Every EventName is unique across the whole repo and has exactly one
   eventType; eventTypes are unique across EventNames.
4. Consecutive minor versions within a major satisfy the append-only policy.
5. Each EventName has at most 2 live majors; retired majors are never reused.
6. Every union is unambiguous, so a decoded value always identifies its branch.
7. The loaded set is immutable and safe for concurrent reads.

---

## 3. Repository layout (schemas)

```
<root>/<producer>/<EventName>/<EventName>-<major>.<minor>.avsc
<root>/<producer>/<EventName>/<EventName>-<major>.retired     (empty marker; see Section 14)
```

- Record `name` = `EventName`.
- Record `namespace` ends with `.v<major>` (optionally with a configured
  prefix, e.g. `com.example.orders.v1`).
- Custom attribute (default name `eventType`) declares the event. Avro ignores
  unknown attributes and PCF strips them, so it is metadata, not part of the
  fingerprint.

Example (`orders/OrderPlaced/OrderPlaced-1.1.avsc`):

```json
{
  "type": "record",
  "name": "OrderPlaced",
  "namespace": "com.example.orders.v1",
  "eventType": "ORDER.PLACED",
  "fields": [
    {"name": "orderId", "type": "string"},
    {"name": "note", "type": ["null", "string"], "default": null}
  ]
}
```

---

## 4. Code layout (Go module)

```
avro-git-registry/            module: github.com/GolfRider/avro-git-registry
  avroschema/                 the whole library: one Go package
    header.go                 SOE header: C3 01 + fingerprint (stdlib only)
    load.go                   load .avsc files, rules L1-L14, fingerprint index
    compat.go                 append-only evolution policy (C1-C7)
    codec.go                  Encoder / Decoder, rejection Reasons
    avro.go                   the ONLY file that imports the Avro library
    *_test.go
  cmd/avro-git-registry/      CLI (main package): check, diff, fingerprint, inspect
  testdata/                   fixture schema trees and golden vectors
  examples/                   separate Go module (own go.mod)
    kafka/                    v1 demo: Redpanda broker + franz-go client
                              (later, optional: nats/ to prove portability)
  docs/                       DESIGN.md (this file), NOTES.md
```

Rules:
- One library package, `avroschema`, kept small on purpose so readers can
  understand the repo quickly. Callers write `avroschema.Load(...)`,
  `avroschema.NewDecoder(...)`.
- Only `avroschema/avro.go` imports the Avro library
  (`github.com/twmb/avro`, latest release; verify the API in Phase 0). All
  other files call the small unexported wrapper in `avro.go`. If the library
  falls short, `github.com/hamba/avro` is the fallback and only `avro.go`
  changes. The compiler does not enforce this rule; code review does.
- `header.go` uses the standard library only.
- The library must not import any messaging client (Kafka, NATS or other).
  Its public API takes and returns `[]byte`. Transport concerns (topics,
  keys, headers, tombstones, offsets, routing to a DLQ) belong to the caller.
- `examples/kafka/` may use a Kafka client (e.g. `github.com/twmb/franz-go`);
  each example lives in the separate `examples` module.
- Trade-off accepted: splitting into several packages later would change
  import paths. Fine for a reference implementation.

---

## 5. Load-time validation (load.go)

`Load` checks every rule, collects **all** violations (not just the first),
and returns either a valid `*Set` or a `*LoadError`. The CLI `check` command
and consumer startup run the same code.

Each violation carries: rule ID, file path, message.

| ID | Rule |
|---|---|
| L1 | Path matches `<producer>/<EventName>/<EventName>-<major>.<minor>.avsc`. Producer: `^[a-z0-9][a-z0-9-]*$`. EventName: `^[A-Z][A-Za-z0-9]*$`. Versions: `^(0\|[1-9][0-9]*)$` (no leading zeros). |
| L2 | Directory EventName equals file-name EventName. |
| L3 | File parses as a valid Avro schema (library validates names, types, defaults). |
| L4 | Top-level type is `record`; record `name` equals EventName. |
| L5 | `namespace` ends with `.v<major>`; if a prefix is configured, it starts with it. |
| L6 | eventType attribute is present and is a non-empty string. |
| L7 | Configured envelope fields are present with exactly the configured types. |
| L8 | EventName is unique across the whole repo (one producer directory per EventName). All versions of one EventName share the same eventType; no two EventNames share an eventType. |
| L9 | No two files have the same fingerprint (catches "versions" differing only in doc/aliases/default/logicalType). |
| L10 | Per EventName, majors start at 1 and are contiguous, counting both live majors (with `.avsc` files) and retired majors (with a `.retired` marker). A major is live or retired, never both. At most 2 majors are live. Within each live major, minors start at 0 with no gaps. |
| L11 | Each minor `N` (N ≥ 1) passes the append-only policy against minor `N-1` of the same major (Section 6). |
| L12 | Hidden files/dirs and `*.md` files are ignored. Every other file must be an `.avsc` matching L1 or an empty `<EventName>-<major>.retired` marker in its EventName directory; anything else (e.g. a mistyped extension) is an L12 violation. |
| L13 | Every union default is valid for the union's **first** branch (Avro spec; some libraries accept other branches, other languages reject them). Applies to field defaults anywhere in the schema. |
| L14 | No ambiguous unions: within one union, no two branches decode to the same Go type (Section 8 type table). Examples rejected: two records, a record and a map, enum and string, fixed and bytes, `date` and `timestamp-millis`. `["null", T]` and unions of distinct kinds are fine. (Avro itself already forbids two unnamed branches of the same type, e.g. two arrays or `long` + `timestamp-millis`; the parser reports those as L3.) |

Notes:
- Each `.avsc` file is self-contained (no named types shared across files).
- Output order of violations and of `Set.All()` is deterministic (sorted by
  path).
- `Load` takes an `fs.FS`: `os.DirFS` for CI and local use, `embed.FS`
  (`//go:embed`) to compile the schemas into a consumer binary, so production
  needs no schema files on disk. The example uses `embed.FS`.
- "Never edit a released file" cannot be checked from the files alone. It is
  enforced in the schema repo's CI with a git diff step (Phase 5): any
  modified `.avsc` fails the PR; a deleted `.avsc` is allowed only when the
  same PR deletes every file of that major and adds its `.retired` marker;
  a `.retired` marker may never be deleted.

---

## 6. Evolution policy: append-only within a major (compat.go)

**Rule:** a minor version may only add new fields that have a default. Every
existing field and every existing named type stays exactly as it was. Any
other change is a new major version (new namespace, so a new fingerprint).

Why this is sufficient: adding a field with a default is compatible in both
directions (old readers ignore it; new readers use the default for old data).
If that is the only permitted change, nothing else can break. Append-only
also chains, so checking against the previous minor is enough.

Algorithm for `CheckAppendOnly(prev, next *Schema)`; all checks run, all
violations are returned:

| ID | Check |
|---|---|
| C1 | Same record full name (name + namespace). |
| C2 | `next` has at least the fields of `prev`, in the same order; new fields only at the end. |
| C3 | Each existing field is identical after normalization (below). This includes `type`, `default`, `order`, `aliases`, `logicalType` and custom attributes. |
| C4 | Every named type (record, enum, fixed) defined anywhere in `prev` exists in `next` with an identical normalized definition. Fields that refer to a named type by name would otherwise hide a changed definition. |
| C5 | Every new field has a `default` (validity is enforced by the parser). |
| C6 | Top-level eventType unchanged. |
| C7 | Second opinion: the library's compatibility check passes in both directions (`prev`→`next` and `next`→`prev`). If C1–C6 pass but C7 fails, report a "policy/library disagreement" violation. |

Normalization (used by C3, C4 and L7): every name reference is resolved to
its full name (so `"Address"` and `"com.x.v1.Address"` are equal), `doc` is
removed at every level, object keys are sorted, and numbers are kept exact
(no float64 round trip).

Consequences to state plainly in the README: a minor cannot add a field to a
nested record, add an enum symbol, or widen a type. Each of those is a new
major.

Known limit (document it, cannot be checked): a change of meaning with the
same type (e.g. cents → dollars in a `long`) passes every check. Only code
review catches it.

---

## 7. Wire format (header.go)

```
byte 0-1   C3 01                marker (SOE v1)
byte 2-9   fingerprint          uint64, little-endian
byte 10..  Avro binary body
```

```go
package avroschema // header.go

const HeaderLen = 10

type Fingerprint uint64

func (f Fingerprint) String() string // 16 lowercase hex digits of the uint64

func AppendHeader(dst []byte, fp Fingerprint) []byte
func ParseHeader(msg []byte) (fp Fingerprint, body []byte, err error)

var (
    ErrNotSingleObject = errors.New(...) // len < 10 or marker mismatch
)
```

Byte-order rule: `Fingerprint` is the numeric Rabin value. On the wire it is
little-endian. A `hash.Hash64`'s `Sum` returns big-endian bytes, so never copy
`Sum` output to the wire directly; use `Sum64()` and
`binary.LittleEndian`. Tests must prove the header matches the library's own
SOE output and the golden vectors (Section 10).

---

## 8. Public API (sketch; refine in implementation)

```go
package avroschema // load.go

type Version struct{ Major, Minor int }

// ParseVersion parses "<major>.<minor>" for versions in config, with the
// file-name rule (no prefix, no leading zeros, major ≥ 1). ErrInvalidVersion.
func ParseVersion(s string) (Version, error)

type Config struct {
    NamespacePrefix    string          // optional
    EventTypeAttribute string          // default "eventType"
    Envelope           []EnvelopeField // required fields in every schema
}

type EnvelopeField struct {
    Name string
    Type json.RawMessage // exact Avro type JSON, compared normalized
}

type Schema struct {
    Producer, EventName, EventType string
    Version     Version
    Path        string
    Fingerprint Fingerprint
    Canonical   []byte // PCF
    Raw         []byte // original file bytes
    // unexported: parsed schema handle from avro.go
}

type Set struct{ /* immutable */ }

func Load(fsys fs.FS, cfg Config) (*Set, error) // error is *LoadError

func (s *Set) ByFingerprint(fp Fingerprint) (*Schema, bool)
func (s *Set) Get(eventName string, v Version) (*Schema, bool)
func (s *Set) All() []*Schema // sorted by path

type Violation struct{ Rule, Path, Msg string }
type LoadError struct{ Violations []Violation }
```

```go
package avroschema // codec.go

type Reason int

const (
    ReasonNotSingleObject Reason = iota + 1
    ReasonUnknownFingerprint
    ReasonDecodeFailed
    ReasonTrailingBytes
    ReasonEventTypeMismatch
)

// String returns stable snake_case values for metric labels and DLQ headers:
// "not_single_object", "unknown_fingerprint", "decode_failed",
// "trailing_bytes", "event_type_mismatch". These strings are public API.
func (r Reason) String() string

type DecodeError struct {
    Reason      Reason
    Fingerprint Fingerprint // zero if not parsed
    Err         error           // wrapped cause, may be nil
}

type Options struct {
    EventTypeField string // optional: record field carrying the event type
}

func NewEncoder(set *Set, opts Options) *Encoder
func (e *Encoder) Append(dst []byte, eventName string, v Version, value any) ([]byte, error)
// AppendSchema: same, with a schema resolved once at startup (Set.Get), so
// a wrong pin fails at startup. The schema must come from the encoder's Set.
func (e *Encoder) AppendSchema(dst []byte, s *Schema, value any) ([]byte, error)

func NewDecoder(set *Set, opts Options) *Decoder
func (d *Decoder) Decode(msg []byte) (*Schema, map[string]any, error)
```

v1 deliberately has only generic decode. Typed decode (`DecodeInto`), a
`Latest` helper and other conveniences can be added later without breaking
the API.

Decode algorithm (stop at first failure, return `*DecodeError`):
1. `ParseHeader` → `ReasonNotSingleObject`.
2. `set.ByFingerprint` → `ReasonUnknownFingerprint`.
3. Decode the body with the writer schema → `ReasonDecodeFailed` (wrap cause).
4. Remaining bytes after decode → `ReasonTrailingBytes`.
5. If `EventTypeField` is set: the decoded field must equal the schema's
   eventType → `ReasonEventTypeMismatch`.

Encoder: refuses unknown (eventName, version); refuses a `map[string]any`
value for a record (at any depth) that has a key which is not a field of that
record, so a misspelled field never silently becomes its default; if
`EventTypeField` is set, refuses a value whose event type differs from the
schema's (fail at the producer, not the consumer). L14 guarantees a map value
in a union matches at most one branch, so the key check is unambiguous.

Generic decode uses native Avro types (no JSON round-trip). Union values are
the bare branch value; L14 makes this lossless. Every Avro type is supported:

| Avro type | Go value (decode; also accepted by encode) |
|---|---|
| null | `nil` |
| boolean | `bool` |
| int, long | `int32`, `int64` (encode also accepts other Go integers) |
| float, double | `float32`, `float64` |
| bytes, fixed | `[]byte` (encode also accepts `[N]byte` for fixed) |
| string, enum | `string` |
| array | `[]any` |
| map, record | `map[string]any` |
| decimal (bytes or fixed) | `*big.Rat` |
| uuid (string) | `string` |
| date, timestamp-millis/micros/nanos, local-timestamp-millis/micros/nanos | `time.Time` (UTC) |
| time-millis, time-micros | `time.Duration` |
| duration (fixed 12) | the library's duration value (wrapped in `avro.go`; exact type fixed in Phase 4) |

Recursive records are supported. Re-encoding a decoded value with the same
schema gives identical bytes (tested).

Concurrency: `Set`, `Encoder` and `Decoder` are safe for concurrent use; no
global state; `Append`-style APIs let callers reuse buffers.

Robustness: library code never panics on input bytes. The Avro library
bounds every length prefix by the remaining input (verified in Phase 0, see
NOTES.md), so no extra size limit is needed; fuzzing re-checks it. Empty
messages (e.g. Kafka tombstones) return `ReasonNotSingleObject`; callers
decide how to treat tombstones.

---

## 9. CLI

```
avro-git-registry check [--config file] <schema-root>   run Load; print violations; exit 1 if any
avro-git-registry diff <prev.avsc> <next.avsc>          run the append-only policy; explain result
avro-git-registry fingerprint <file.avsc>               print fingerprint (uint64 hex) and SOE header hex
```

- Output: one line per violation: `RULE  path  message`.
- Deferred (not v1): `inspect` command, `--json` output.
- Exit codes: 0 success, 1 validation failure, 2 usage or I/O error.
- Config file: JSON (stdlib only), mapping to `avroschema.Config`.

---

## 10. Testing

- Table-driven tests: every rule L1–L14 and C1–C7 has at least one passing and
  one failing case. Prefer `fstest.MapFS` inline fixtures; use `testdata/`
  for larger trees.
- Golden fingerprints: use the Apache Avro project's official normalization
  test vectors, `share/test/data/schema-tests.txt` in the apache/avro repo
  (each case: input schema, expected canonical form, and for many cases the
  64-bit fingerprint). Copy the file into `testdata/` with its Apache-2.0
  license header and a note of the source commit. Parse it in a test and
  assert our PCF bytes and fingerprints match for every case.
  - Fingerprints in that file are signed decimal (Java `long`). Convert with
    `uint64(int64(v))`; never parse them as unsigned.
  - Cases the Avro library cannot parse (if any) are listed explicitly in the
    test as known skips with a reason, never silently dropped.
  - No Java or Docker step is needed. Fallback only if the file proves
    insufficient: a one-off script using the Java library's
    `org.apache.avro.SchemaNormalization.parsingFingerprint64`.
- Byte-order test: header from `AppendHeader` equals the library's own SOE
  header for the same schema.
- Pitfall tests (named, they double as article evidence):
  - minor that changes only a `default` → L9 duplicate fingerprint
  - change only `logicalType` → L9 (and C3 if a field change rides along)
  - changed named type referenced elsewhere → C4
  - optional → required → C3, and bytes differ
  - producer deploys before consumer → `ReasonUnknownFingerprint`, never mis-decode
  - bare Avro (no marker) → `ReasonNotSingleObject`
  - body + extra bytes → `ReasonTrailingBytes`
  - meaning-only change passes (test documents the known limit)
  - misspelled field name on encode → rejected, not silently defaulted
  - union default matching only a later branch → L13
  - `["null", RecordA, RecordB]` → L14
  - message from a retired major → `ReasonUnknownFingerprint`
- All-types round trip: one schema using every Avro type and logical type
  (Section 8 table) encodes, decodes to the documented Go types, and
  re-encodes to identical bytes.
- Cross-language vectors (`testdata/vectors/`): for a set of schemas, the
  value (as JSON, with the type mapping documented next to it) and the exact
  SOE message bytes in hex. A Go test asserts our encoder produces exactly
  those bytes and our decoder reads them back. Other languages check their
  implementation against the same files (Section 14).
- Fuzz: `ParseHeader`, `Decoder.Decode` (no panics, errors only).
- `go test -race ./...` must pass.
- Benchmarks: SOE encode/decode vs plain Avro encode/decode of the same small
  record (the cost of the header and lookup); `Load` with ~1,000 generated
  schemas; header size overhead per message. Record numbers and machine
  details in `docs/NOTES.md`.
- Library tests never need a broker: they run on `[]byte` only.
- Integration demo (`examples/kafka/`, build tag `integration`): Redpanda via
  Docker Compose, producer + consumer + DLQ topic, counter per Reason.

---

## 11. Quality bar

- Latest stable Go; `gofmt`, `go vet` clean; `staticcheck` clean if installed.
- Errors wrapped with `%w`; typed errors usable with `errors.As`/`errors.Is`.
- Doc comments on every exported identifier; runnable `Example` functions for
  the main flows.
- README: problem, quick start, layout rules, evolution rule, limits, and how
  to migrate bare-Avro producers.
- A reader can run the demo with one command (`make demo` or
  `docker compose up`) within five minutes of cloning.
- `Example` functions are short and readable: they double as the code
  snippets in the article.
- GitHub Actions: vet, test with `-race`, short fuzz smoke run.
- Clean-room: written from scratch; no employer code.

---

## 12. Phases

Each phase: plan → tests first → implementation → all checks green → short
explanation of key decisions → author review → commit.

| Phase | Deliverable | Done when |
|---|---|---|
| 0 | Spike: confirm library API (parse, PCF, Rabin, SOE helpers, decode remainder, schema introspection for named types, compatibility check arg order); import Apache Avro's `schema-tests.txt` vectors and check them; `docs/NOTES.md` with findings | Findings written; `avro.go` wrapper functions agreed |
| 1 | `header.go` | Tests + fuzz pass; byte order proven |
| 2 | `load.go` with L1–L10, L12–L14; CLI `check` | All rule tests pass; violations aggregated and sorted |
| 3 | `compat.go` C1–C7; wire into L11; CLI `diff` | All policy tests pass, incl. named-type case |
| 4 | `codec.go` Encoder/Decoder + Reasons; all-types round trip; cross-language vectors | Pitfall tests, fuzz, race, benchmarks pass |
| 5 | CLI `fingerprint`; README (incl. Section 14 contract and operations); CI workflow for this repo; sample CI workflow for a schema repo (`check` + immutable-files git diff with the retire rule + bundle release on merge) | CI green on GitHub |
| 6 | `examples/kafka/` Redpanda demo with DLQ, schemas via `embed.FS`, one-command run | Demo runs end to end from a fresh clone |
| Later | Optional: `examples/nats/` (JetStream) to prove portability, Benthos-family plugin (Bento first, then Redpanda Connect; processors `avro_git_registry_decode`, later `avro_git_registry_encode`), `DecodeInto`, `inspect` | Not part of v1 |

---

## 13. Open decisions (defaults chosen; author confirms)

| Decision | Default in this spec |
|---|---|
| Module path / repo / CLI name | github.com/GolfRider/avro-git-registry; CLI `avro-git-registry` (decided) |
| Version numbering | majors from 1 contiguous, retired via `.retired` marker, never reused; minors from 0 contiguous (L10) (decided) |
| Live majors per event | at most 2 (L10) (decided) |
| Union values | bare; ambiguous unions rejected (L14) (decided) |
| Schema distribution | versioned bundle released from the schema repo (Section 14) (decided) |
| Non-Go languages in v1 | documented contract + cross-language vectors; no non-Go code (decided) |
| Topics | may carry several event types; one owning producer per topic (convention, not enforced) (decided) |
| Producer directory naming | lowercase kebab-case |
| Cross-file named types | not allowed; files self-contained |
| New fields position | appended at end only (C2) |
| `doc` in compat comparison | ignored |
| Envelope fields | none by default; configured per repo |
| Event type field in records | optional (`Options.EventTypeField`) |
| License | TBD by author |
---

## 14. Cross-language contract and operations

The Go library is one implementation of a language-neutral contract.
Producers and consumers may be written in any language.

### Contract (every language)

1. Schemas come from one Git repo, one immutable `.avsc` file per version.
2. Every message is Avro single-object encoding: `C3 01` + 8-byte
   little-endian CRC-64-AVRO fingerprint of the schema's PCF + Avro binary
   body (Section 7). Java supports it natively; other languages need only
   PCF, CRC-64-AVRO and plain Avro binary.
3. Producers use the schema files from the pinned bundle **verbatim**. Never
   a hand-written or edited copy: PCF strips `logicalType` and defaults, so an
   edited copy (e.g. `timestamp-micros` instead of `-millis`) has the **same
   fingerprint** and consumers would misread values. The cross-language
   vectors (Section 10) let any implementation prove it matches.
4. Evolution: within a major, only append fields with defaults; anything
   else is a new major (Section 6).

Known limit: SOE is not the Confluent wire format, so Confluent tooling
(Kafka Connect `AvroConverter`, ksqlDB, registry-aware UIs) cannot read
these messages without a small custom converter. Transport headers (e.g. an
event-type header for routing) are allowed as hints only; the payload is
authoritative.

### Distribution: a versioned schema bundle

Every merge to the schema repo's main branch (after `check` and the
immutable-files diff pass) tags a release with a bundle: the `.avsc` tree
plus a manifest listing each file and its fingerprint. Teams pin a bundle
version and upgrade it like any dependency. Go services embed it with
`embed.FS`.

### Operational rules

1. **Consumers load the full bundle**, not a subset. Then "unknown
   fingerprint" has exactly one meaning: the consumer's bundle is too old.
2. **Consumers upgrade the bundle before producers use a new version.** If
   the order is wrong, nothing is lost or mis-decoded: messages go to the DLQ
   as `unknown_fingerprint` and are replayed after the upgrade.
3. **A consumer decodes with the exact writer schema** found by fingerprint.
   Events it does not handle are skipped, not sent to the DLQ; it can check
   `ParseHeader` + `Set.ByFingerprint` before decoding.
4. **Anything that cannot be decoded goes to the DLQ** with its Reason
   string (Section 8). DLQ retention must cover the bundle-upgrade window so
   replay always works.
5. **Topics** may carry several event types. Convention: each topic has one
   owning producer and carries only that producer's events (not enforced by
   the library).

### Lifecycle of a major

1. **Live:** at most 2 live majors per event (current and previous), enforced
   by L10. Minors cost nothing to keep: one consumer codebase per major reads
   all its minors.
2. **Deprecated:** communication only (announcement and date). Not enforced
   in code, because an enforced state would break running producers on a
   bundle upgrade.
3. **Retire** when all of these hold: producers have migrated; consumer
   metrics show no messages with the old major's fingerprints; topic and DLQ
   retention have passed since the last such message. One PR deletes every
   file of the major and adds the empty `<EventName>-<major>.retired` marker.
4. **Never reused:** the marker stays forever, so the major number cannot
   come back with another meaning (L10). A late message from a retired major
   goes to the DLQ as `unknown_fingerprint`; it is never mis-decoded.

### What each person needs to know

- Producer developer: add a field with a default → new minor; anything else
  → new major; CI says if it's wrong; use the bundle's files verbatim.
- Consumer developer: upgrade the bundle first; load all of it; decode by
  fingerprint; unknown → DLQ.
- Platform engineer: watch DLQ counts per Reason; replay after a bundle
  upgrade; retire majors with the checklist above.
