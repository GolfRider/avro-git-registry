package main

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/GolfRider/avro-git-registry/avroschema"
)

// schemaFS is the consumer's schema bundle, compiled into the binary.
// It is a copy of ../schema-repo/schemas (TestSchemasMatchKit keeps them
// equal); a real service embeds the released bundle it pins.
//
//go:embed schemas
var schemaFS embed.FS

// loadBundle loads the embedded bundle. The consumer loads all of it, so
// "unknown fingerprint" can only mean "this bundle is too old" (DESIGN.md
// Section 14, rule 1).
func loadBundle() (*avroschema.Set, error) {
	root, err := fs.Sub(schemaFS, "schemas")
	if err != nil {
		return nil, err
	}
	return avroschema.Load(root, avroschema.Config{})
}

// action is what the consumer does with one message.
type action int

const (
	actHandle action = iota + 1 // decoded; business logic runs
	actSkip                     // a valid event this consumer does not handle
	actDLQ                      // cannot be decoded; goes to the DLQ
)

// outcome is the result of classifying one message.
type outcome struct {
	action action
	schema *avroschema.Schema // actHandle, actSkip
	value  map[string]any     // actHandle
	reason avroschema.Reason  // actDLQ
	err    error              // actDLQ
}

// consumer decides what happens to each message. It has no Kafka code, so
// it is tested without a broker.
type consumer struct {
	set     *avroschema.Set
	dec     *avroschema.Decoder
	handles map[string]bool // EventNames this consumer processes
}

func newConsumer(set *avroschema.Set, handles ...string) *consumer {
	h := make(map[string]bool, len(handles))
	for _, n := range handles {
		h[n] = true
	}
	return &consumer{set: set, dec: avroschema.NewDecoder(set, avroschema.Options{}), handles: h}
}

// classify applies DESIGN.md Section 14, rules 3 and 4:
//   - a known event this consumer does not handle is skipped, without
//     decoding the body (the header alone names the schema);
//   - everything else is decoded with the exact writer schema;
//   - anything that cannot be decoded goes to the DLQ with its Reason.
func (c *consumer) classify(msg []byte) outcome {
	if fp, _, err := avroschema.ParseHeader(msg); err == nil {
		if s, ok := c.set.ByFingerprint(fp); ok && !c.handles[s.EventName] {
			return outcome{action: actSkip, schema: s}
		}
	}
	s, v, err := c.dec.Decode(msg)
	if err != nil {
		var de *avroschema.DecodeError
		if !errors.As(err, &de) {
			// Decode only returns *DecodeError; this guards future changes.
			return outcome{action: actDLQ, err: fmt.Errorf("unexpected decode error: %w", err)}
		}
		return outcome{action: actDLQ, reason: de.Reason, err: err}
	}
	return outcome{action: actHandle, schema: s, value: v}
}
