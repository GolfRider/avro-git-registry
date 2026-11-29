# Kafka demo (Redpanda + franz-go)

A producer and a consumer that share schemas from Git, with no schema
registry. The consumer decodes every message with the exact schema it was
written with (found by the fingerprint in the message) and sends anything it
cannot decode to a DLQ topic, labelled with the reason.

```sh
cd examples/kafka
make demo      # starts Redpanda in Docker, produces 7 messages, consumes them
make down      # stops Redpanda and deletes its data
```

Requires Docker and Go. Output:

```
handled  OrderPlaced 1.0  orderId=o-1
handled  OrderPlaced 1.1  orderId=o-2
skipped  OrderShipped 1.0  (not handled here)
dlq      unknown_fingerprint  partition 0 offset 3
dlq      not_single_object    partition 0 offset 4
dlq      decode_failed        partition 0 offset 5
dlq      trailing_bytes       partition 0 offset 6

handled 2, skipped 1, dlq 4
  dlq{reason=decode_failed} 1
  ...
```

## The messages

| Message | What the consumer does | Why |
|---|---|---|
| OrderPlaced 1.0 and 1.1 | decodes | One consumer reads every minor of a major. |
| OrderShipped 1.0 | skips | It does not handle this event. The header names the schema, so the body is never decoded. |
| OrderPlaced 1.2 | DLQ `unknown_fingerprint` | The producer upgraded its bundle before the consumer did. Replay after the consumer upgrades. |
| Bare Avro | DLQ `not_single_object` | A legacy producer without the header. |
| Truncated | DLQ `decode_failed` | Corrupt body. |
| Trailing bytes | DLQ `trailing_bytes` | Extra bytes after a complete value. |

## How it is built

- `consumer.go`: the decision for one message (decode, skip or DLQ). No
  Kafka code; unit-tested in `demo_test.go`.
- `kafka.go`: franz-go producer and consumer. A DLQ record keeps the
  original key, value and headers and adds `dlq-reason`, `dlq-error`,
  `dlq-source-topic`, `dlq-source-partition` and `dlq-source-offset`.
- `scenario.go`: the demo messages. The producer's bundle is the
  consumer's plus OrderPlaced 1.2.
- `schemas/`: a copy of `../schema-repo/schemas`, compiled in with
  `embed.FS`. A real service embeds the bundle version it pins.

Delivery is at least once. Offsets are committed only after the batch's DLQ
records are written. If a DLQ write fails, nothing is committed and the
batch is redelivered on restart. A rerun of `make demo` continues from the
committed offsets.

Empty values (Kafka tombstones) go to the DLQ as `not_single_object`. On a
compacted topic a real consumer would skip them first.

## Tests

```sh
make test               # no broker
make test-integration   # starts Redpanda; full run with unique topics, checks the DLQ contents
```
