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
3. Every EventName has exactly one eventType; eventTypes are unique across
   EventNames.
4. Consecutive minor versions within a major satisfy the append-only policy.
5. The loaded set is immutable and safe for concurrent reads.

---

## 3. Repository layout (schemas)

```
<root>/<producer>/<EventName>/<EventName>-<major>.<minor>.avsc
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
    load.go                   load .avsc files, rules L1-L12, fingerprint index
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
| L8 | All versions of one EventName share the same eventType; no two EventNames share an eventType. |
| L9 | No two files have the same fingerprint (catches "versions" differing only in doc/aliases/default/logicalType). |
| L10 | Majors are positive integers (gaps allowed, so an old major can be retired by deleting all its files once its data is past retention). Within each major, minors start at 0 with no gaps; individual minors are never deleted. |
| L11 | Each minor `N` (N ≥ 1) passes the append-only policy against minor `N-1` of the same major (Section 6). |
| L12 | Files not ending in `.avsc` are ignored; hidden files/dirs are ignored; an `.avsc` file outside the pattern is an L1 violation. |

Notes:
- Each `.avsc` file is self-contained (no named types shared across files).
- Output order of violations and of `Set.All()` is deterministic (sorted by
  path).
- `Load` takes an `fs.FS`: `os.DirFS` for CI and local use, `embed.FS`
  (`//go:embed`) to compile the schemas into a consumer binary, so production
  needs no schema files on disk. The example uses `embed.FS`.
- "Never edit a released file" cannot be checked from the files alone. It is
  enforced in the schema repo's CI with a git diff step (Phase 5): any
  modified `.avsc`, or any deleted `.avsc` that is not part of removing a
  whole major, fails the PR.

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
| C3 | Each existing field is identical after normalization: compare the field's JSON with `doc` removed and object keys sorted. This includes `type`, `default`, `order`, `aliases` and `logicalType`. |
| C4 | Every named type (record, enum, fixed) defined anywhere in `prev` exists in `next` with an identical normalized definition. Fields that refer to a named type by name would otherwise hide a changed definition. |
| C5 | Every new field has a `default` (validity is enforced by the parser). |
| C6 | Top-level eventType unchanged. |
| C7 | Second opinion: the library's compatibility check passes in both directions (`prev`→`next` and `next`→`prev`). If C1–C6 pass but C7 fails, report a "policy/library disagreement" violation. |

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

Encoder: refuses unknown (eventName, version); if `EventTypeField` is set,
refuses a value whose event type differs from the schema's (fail at the
producer, not the consumer).

Generic decode uses native Avro types (no JSON round-trip): `int`→`int32`,
`long`→`int64`, logical types → Go types per the library; union values are the
bare branch value.

Concurrency: `Set`, `Encoder` and `Decoder` are safe for concurrent use; no
global state; `Append`-style APIs let callers reuse buffers.

Robustness: library code never panics on input bytes. Verify how the Avro
library guards against huge length prefixes (arrays, maps, strings, bytes);
add a configurable limit if needed. Empty messages (e.g. Kafka tombstones)
return `ReasonNotSingleObject`; callers decide how to treat tombstones.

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

- Table-driven tests: every rule L1–L12 and C1–C7 has at least one passing and
  one failing case. Prefer `fstest.MapFS` inline fixtures; use `testdata/`
  for larger trees.
- Golden fingerprints: generate vectors with the reference Java implementation
  (`org.apache.avro.SchemaNormalization.parsingFingerprint64`) or the Avro
  project's own normalization test vectors, commit them under `testdata/`,
  and assert PCF bytes and fingerprints match. This proves interoperability.
  Generation is a one-off (e.g. a Java snippet run in Docker); commit the
  outputs and the script; CI does not need Java.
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
| 0 | Spike: confirm library API (parse, PCF, Rabin, SOE helpers, decode remainder, schema introspection for named types, compatibility check arg order); golden vectors; `docs/NOTES.md` with findings | Findings written; `avro.go` wrapper functions agreed |
| 1 | `header.go` | Tests + fuzz pass; byte order proven |
| 2 | `load.go` with L1–L10, L12; CLI `check` | All rule tests pass; violations aggregated and sorted |
| 3 | `compat.go` C1–C7; wire into L11; CLI `diff` | All policy tests pass, incl. named-type case |
| 4 | `codec.go` Encoder/Decoder + Reasons | Pitfall tests, fuzz, race, benchmarks pass |
| 5 | CLI `fingerprint`; README; CI workflow for this repo; sample CI workflow for a schema repo (`check` + immutable-files git diff) | CI green on GitHub |
| 6 | `examples/kafka/` Redpanda demo with DLQ, schemas via `embed.FS`, one-command run | Demo runs end to end from a fresh clone |
| Later | Optional: `examples/nats/` (JetStream) to prove portability, Redpanda Connect plugin, `DecodeInto`, `inspect` | Not part of v1 |

---

## 13. Open decisions (defaults chosen; author confirms)

| Decision | Default in this spec |
|---|---|
| Module path / repo / CLI name | github.com/GolfRider/avro-git-registry; CLI `avro-git-registry` (decided) |
| Version numbering | majors positive (old majors retirable), minors from 0 contiguous (L10) |
| Producer directory naming | lowercase kebab-case |
| Cross-file named types | not allowed; files self-contained |
| New fields position | appended at end only (C2) |
| `doc` in compat comparison | ignored |
| Envelope fields | none by default; configured per repo |
| Event type field in records | optional (`Options.EventTypeField`) |
| License | TBD by author |