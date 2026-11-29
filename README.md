# avro-git-registry

Strict, versioned Avro schemas for event streams, **without a central schema
registry**. Git is the registry; every message carries its schema's
fingerprint; consumers decode each message with the exact schema it was
written with.

- **Go library** (`avroschema`): load and validate a schema tree, encode and
  decode messages. Transport-agnostic: it works on `[]byte` (Kafka, NATS,
  queues, files).
- **CLI** (`avro-git-registry`): the CI gate for a schema repository.
- **Language-neutral contract**: producers and consumers may use any
  language (see [Cross-language contract](#cross-language-contract)).

The full specification is [docs/DESIGN.md](docs/DESIGN.md).

## The model

1. **One file per version**, never edited:
   `<producer>/<EventName>/<EventName>-<major>.<minor>.avsc`.
2. **A minor only appends fields that have defaults**, at the end.
3. **Anything else is a new major**, with a new namespace ending in `.v<major>`.
4. **`avro-git-registry check` must pass**, or the change does not merge.

Every message is Avro [single-object encoding](https://avro.apache.org/docs/current/specification/#single-object-encoding):

```
C3 01 | 8-byte CRC-64-AVRO fingerprint (little-endian) | Avro binary body
```

## Quick start

Install the CLI and check a schema tree:

```sh
go install github.com/GolfRider/avro-git-registry/cmd/avro-git-registry@latest
avro-git-registry check schemas/
```

Use the library (schemas compiled into the binary with `embed.FS`):

```go
//go:embed schemas
var schemaFS embed.FS

root, _ := fs.Sub(schemaFS, "schemas")
set, err := avroschema.Load(root, avroschema.Config{})
if err != nil {
    log.Fatal(err) // *avroschema.LoadError lists every violation
}

// Producer: resolve the pinned version once at startup (a typo fails here).
v, err := avroschema.ParseVersion(cfg.OrderPlacedVersion) // "1.1"
if err != nil {
    log.Fatal(err)
}
orderPlaced, ok := set.Get("OrderPlaced", v)
if !ok {
    log.Fatalf("OrderPlaced %s is not in the schema bundle", v)
}
enc := avroschema.NewEncoder(set, avroschema.Options{})
msg, err := enc.AppendSchema(nil, orderPlaced,
    map[string]any{"orderId": "o-42", "customerId": "c-7", "totalCents": int64(1999),
        "placedAt": time.Now(), "note": nil})
// errors.Is(err, avroschema.ErrUnknownField): a misspelled field name.

// Consumer: no version anywhere; the message's fingerprint picks the schema.

dec := avroschema.NewDecoder(set, avroschema.Options{})
schema, value, err := dec.Decode(msg)
var de *avroschema.DecodeError
if errors.As(err, &de) {
    // Route to a DLQ; de.Reason.String() is a stable label:
    // not_single_object, unknown_fingerprint, decode_failed,
    // trailing_bytes, event_type_mismatch.
}
```

Runnable examples are in [avroschema/example_test.go](avroschema/example_test.go).
An end-to-end Kafka demo (Redpanda, DLQ, one command) is in
[examples/kafka](examples/kafka).

## Layout rules (checked by `check`)

| Rule | Meaning |
|---|---|
| L1, L2, L12 | Path is `<producer>/<EventName>/<EventName>-<major>.<minor>.avsc`; producer is lowercase kebab-case; EventName is PascalCase; no leading zeros. Only `.avsc`, `.retired` markers and `.md` files are allowed (hidden files are ignored). |
| L3, L4 | The file is a valid Avro schema; the top level is a record named EventName. |
| L5 | The namespace ends with `.v<major>` (and starts with the configured prefix, if any). |
| L6, L8 | An `eventType` attribute names the event; it is the same for all versions and unique across events. EventNames are unique across the repo. |
| L7 | Configured envelope fields are present with exactly the configured types. |
| L9 | No two files share a fingerprint (catches "versions" that differ only in doc, defaults or logicalType). |
| L10 | Majors from 1 and contiguous; minors from 0 and contiguous; at most **2 live majors** per event. |
| L11 | Each minor passes the evolution rule against the previous minor. |
| L13 | A union default matches the union's first branch (as the Avro spec says). |
| L14 | No ambiguous unions (two branches that decode to the same Go type, e.g. two records, or enum + string). |

Optional config (`check --config file.json`):

```json
{
  "namespacePrefix": "com.example",
  "eventTypeAttribute": "eventType",
  "envelope": [{"name": "eventId", "type": "string"}]
}
```

## Evolution rule

Within a major, a new minor may **only add fields with a default, at the
end**. Every existing field and every named type stays exactly as it was
(doc comments may change). That keeps old and new versions readable in both
directions. Anything else (rename, remove, change a type, add an enum symbol,
add a field to a nested record) is a **new major**.

`avro-git-registry diff prev.avsc next.avsc` explains whether a change is a
valid minor.

**Known limit:** a change of *meaning* with the same type (cents → dollars in a
`long`) passes every check. Only code review catches it.

## Retiring a major

At most two majors are live per event. To retire the old one, in a single
change:

1. Delete every file of that major.
2. Add an empty marker file `<EventName>-<major>.retired`.

The marker stays forever, so the major number is never reused. Retire only
when producers have migrated, consumer metrics show no messages with the old
fingerprints, and topic and DLQ retention have passed. A late message from a
retired major is rejected as `unknown_fingerprint`; it is never mis-decoded.

## Cross-language contract

- Schemas come from the schema repo's **versioned bundle** (released on every
  merge; see [examples/schema-repo](examples/schema-repo)). Teams pin a bundle
  version.
- Producers use the bundle's schema files **verbatim**. The fingerprint
  ignores `logicalType` and defaults, so a hand-edited copy can share a
  fingerprint while meaning something else.
- Messages are single-object encoded (above). Java supports this natively
  (`BinaryMessageEncoder` / `BinaryMessageDecoder`); other languages need the
  Parsing Canonical Form, CRC-64-AVRO and plain Avro binary.
- [testdata/vectors](testdata/vectors) holds schemas, values (in Avro's JSON
  encoding) and the exact message bytes, so any implementation can prove it
  matches. [examples/java](examples/java) proves it for plain Apache Avro
  (Java): same canonical form, fingerprints and message bytes, in both
  directions (CI checks it).

## Operations

- **Consumers load the full bundle**, so "unknown fingerprint" always means
  "this consumer's bundle is too old".
- **Upgrade consumers before producers** use a new version. If the order is
  wrong, nothing is lost: messages go to the DLQ and are replayed after the
  upgrade. DLQ retention must cover the upgrade window.
- **Skip events you don't handle**: `ParseHeader` + `Set.ByFingerprint` tell you
  the event before decoding.
- **Topics** may carry several event types. Convention: one owning producer per
  topic.

## Limits and non-goals

- No Confluent wire format: Confluent tooling (Kafka Connect `AvroConverter`,
  ksqlDB) needs a small custom converter to read these messages.
- Generic decode only (`map[string]any`, Go types listed in DESIGN.md
  Section 8); no code generation.
- Message values only; keys are out of scope.

## Migrating bare-Avro producers

Messages without the `C3 01` header are rejected as `not_single_object`. To
migrate a topic that has bare Avro:

1. Add the schema to the schema repo and release a bundle.
2. Make consumers accept both formats for a while: when `Decode` returns
   `ReasonNotSingleObject`, fall back to decoding with the known legacy schema
   (caller code; the library never guesses).
3. Switch producers to `Encoder.Append`.
4. Once the topic's retention has passed, remove the fallback.

## Development

```sh
go build ./... && go vet ./... && gofmt -l . && go test -race ./...
go test -run='^$' -fuzz=FuzzParseHeader -fuzztime=30s ./avroschema
go test -run='^$' -fuzz=FuzzDecode -fuzztime=30s ./avroschema
go test ./avroschema -run TestCrossLanguageVectors -update   # only to regenerate vectors
```

Findings and benchmark numbers: [docs/NOTES.md](docs/NOTES.md).

## License

MIT, see [LICENSE](LICENSE).
