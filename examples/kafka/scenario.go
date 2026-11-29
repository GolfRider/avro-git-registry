package main

import (
	"fmt"
	"io/fs"
	"testing/fstest"
	"time"

	"github.com/GolfRider/avro-git-registry/avroschema"
)

// orderPlaced12 is a minor the producer has and the consumer does not yet
// have: the producer upgraded its bundle first (the wrong order, DESIGN.md
// Section 14, rule 2). Its messages must go to the DLQ, never be mis-decoded.
const orderPlaced12 = `{
  "type": "record", "name": "OrderPlaced", "namespace": "com.example.orders.v1",
  "eventType": "ORDER.PLACED",
  "fields": [
    {"name": "orderId", "type": "string"},
    {"name": "customerId", "type": "string"},
    {"name": "totalCents", "type": "long"},
    {"name": "placedAt", "type": {"type": "long", "logicalType": "timestamp-millis"}},
    {"name": "note", "type": ["null", "string"], "default": null},
    {"name": "channel", "type": "string", "default": "web"}
  ]
}`

// loadProducerBundle is the consumer's bundle plus OrderPlaced 1.2.
func loadProducerBundle() (*avroschema.Set, error) {
	files := fstest.MapFS{}
	err := fs.WalkDir(schemaFS, "schemas", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := schemaFS.ReadFile(p)
		if err != nil {
			return err
		}
		files[p[len("schemas/"):]] = &fstest.MapFile{Data: data}
		return nil
	})
	if err != nil {
		return nil, err
	}
	files["orders/OrderPlaced/OrderPlaced-1.2.avsc"] = &fstest.MapFile{Data: []byte(orderPlaced12)}
	return avroschema.Load(files, avroschema.Config{})
}

// demoMessage is one message the demo producer sends, with what the
// consumer is expected to do with it.
type demoMessage struct {
	desc  string
	key   string
	value []byte
	want  string // "handle", "skip", or a Reason string (DLQ)
}

// scenario builds the demo messages: three good ones and one of every
// failure a consumer meets in practice.
func scenario(producer *avroschema.Set) ([]demoMessage, error) {
	enc := avroschema.NewEncoder(producer, avroschema.Options{})
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	encode := func(event string, minor int, value map[string]any) ([]byte, error) {
		msg, err := enc.Append(nil, event, avroschema.Version{Major: 1, Minor: minor}, value)
		if err != nil {
			return nil, fmt.Errorf("encode %s 1.%d: %w", event, minor, err)
		}
		return msg, nil
	}

	placed10, err := encode("OrderPlaced", 0, map[string]any{
		"orderId": "o-1", "customerId": "c-1", "totalCents": int64(1999), "placedAt": at})
	if err != nil {
		return nil, err
	}
	placed11, err := encode("OrderPlaced", 1, map[string]any{
		"orderId": "o-2", "customerId": "c-2", "totalCents": int64(500), "placedAt": at, "note": "gift"})
	if err != nil {
		return nil, err
	}
	shipped, err := encode("OrderShipped", 0, map[string]any{
		"orderId": "o-1", "carrier": "DHL", "shippedAt": at})
	if err != nil {
		return nil, err
	}
	placed12, err := encode("OrderPlaced", 2, map[string]any{
		"orderId": "o-3", "customerId": "c-3", "totalCents": int64(700), "placedAt": at,
		"note": nil, "channel": "app"})
	if err != nil {
		return nil, err
	}

	bare := append([]byte(nil), placed10[avroschema.HeaderLen:]...)  // legacy producer: no header
	truncated := append([]byte(nil), placed11[:len(placed11)-3]...)  // body cut short
	trailing := append(append([]byte(nil), placed10...), 0x00, 0x01) // extra bytes after the value

	return []demoMessage{
		{"OrderPlaced 1.0", "o-1", placed10, "handle"},
		{"OrderPlaced 1.1", "o-2", placed11, "handle"},
		{"OrderShipped 1.0 (not handled by this consumer)", "o-1", shipped, "skip"},
		{"OrderPlaced 1.2 (producer upgraded before consumer)", "o-3", placed12, "unknown_fingerprint"},
		{"bare Avro (legacy producer, no header)", "o-1", bare, "not_single_object"},
		{"truncated message", "o-2", truncated, "decode_failed"},
		{"trailing bytes", "o-1", trailing, "trailing_bytes"},
	}, nil
}
