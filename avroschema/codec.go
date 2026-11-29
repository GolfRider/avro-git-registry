package avroschema

import (
	"errors"
	"fmt"
)

// Reason classifies why a message was rejected. Its String values are
// stable public API, meant for metric labels and DLQ headers.
type Reason int

// Rejection reasons, in the order the decoder checks them.
const (
	// ReasonNotSingleObject: shorter than HeaderLen or no C3 01 marker
	// (includes empty messages such as Kafka tombstones).
	ReasonNotSingleObject Reason = iota + 1
	// ReasonUnknownFingerprint: no loaded schema has the message's
	// fingerprint (the consumer's schema bundle is too old, or the major
	// was retired).
	ReasonUnknownFingerprint
	// ReasonDecodeFailed: the body is not valid for the writer schema.
	ReasonDecodeFailed
	// ReasonTrailingBytes: bytes remain after a complete value.
	ReasonTrailingBytes
	// ReasonEventTypeMismatch: Options.EventTypeField is set and the
	// decoded field differs from the schema's eventType.
	ReasonEventTypeMismatch
)

// String returns "not_single_object", "unknown_fingerprint",
// "decode_failed", "trailing_bytes", "event_type_mismatch", or "unknown".
func (r Reason) String() string {
	switch r {
	case ReasonNotSingleObject:
		return "not_single_object"
	case ReasonUnknownFingerprint:
		return "unknown_fingerprint"
	case ReasonDecodeFailed:
		return "decode_failed"
	case ReasonTrailingBytes:
		return "trailing_bytes"
	case ReasonEventTypeMismatch:
		return "event_type_mismatch"
	}
	return "unknown"
}

// DecodeError is the error returned by Decoder.Decode.
type DecodeError struct {
	// Reason is why the message was rejected.
	Reason Reason
	// Fingerprint is the message's fingerprint; zero if the header did not
	// parse.
	Fingerprint Fingerprint
	// Err is the underlying cause; may be nil.
	Err error
}

// Error implements error.
func (e *DecodeError) Error() string {
	msg := "avroschema: decode: " + e.Reason.String()
	if e.Reason != ReasonNotSingleObject {
		msg += " (fingerprint " + e.Fingerprint.String() + ")"
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap returns the underlying cause.
func (e *DecodeError) Unwrap() error { return e.Err }

// Errors wrapped by EncodeError; test with errors.Is.
var (
	// ErrUnknownSchema: the Set has no schema for the event name and
	// version (Append), or the schema is not from the encoder's Set
	// (AppendSchema).
	ErrUnknownSchema = errors.New("avroschema: unknown event name or version")
	// ErrUnknownField: a map value has a key that is not a field of its
	// record (for example a misspelled field name).
	ErrUnknownField = errors.New("avroschema: unknown field")
	// ErrEventTypeMismatch: the value's event-type field differs from the
	// schema's eventType.
	ErrEventTypeMismatch = errors.New("avroschema: event type mismatch")
)

// EncodeError is the error returned by Encoder.Append.
type EncodeError struct {
	// EventName and Version identify the requested schema.
	EventName string
	// Version is the requested schema version.
	Version Version
	// Err is the cause; it wraps one of the Err* values or a library error.
	Err error
}

// Error implements error.
func (e *EncodeError) Error() string {
	if e.EventName == "" {
		return fmt.Sprintf("avroschema: encode: %v", e.Err)
	}
	return fmt.Sprintf("avroschema: encode %s %s: %v", e.EventName, e.Version, e.Err)
}

// Unwrap returns the cause.
func (e *EncodeError) Unwrap() error { return e.Err }

// Options configure an Encoder or Decoder. The zero value is valid.
type Options struct {
	// EventTypeField, if set, names a record field that must hold the
	// schema's eventType: the encoder refuses other values and the decoder
	// rejects them with ReasonEventTypeMismatch.
	EventTypeField string
}

// Encoder writes single-object encoded messages. It is safe for concurrent
// use.
type Encoder struct {
	set  *Set
	opts Options
}

// NewEncoder returns an Encoder for the schemas in set.
func NewEncoder(set *Set, opts Options) *Encoder { return &Encoder{set: set, opts: opts} }

// Append encodes value with the schema for (eventName, v) and appends the
// message (header + Avro body) to dst. On error it returns dst unchanged
// and an *EncodeError.
//
// Before encoding it rejects map values that carry keys which are not
// fields of their record (at any depth), so a misspelled field never
// silently becomes its default; and, if Options.EventTypeField is set,
// values whose event type differs from the schema's.
func (e *Encoder) Append(dst []byte, eventName string, v Version, value any) ([]byte, error) {
	s, ok := e.set.Get(eventName, v)
	if !ok {
		return dst, &EncodeError{EventName: eventName, Version: v, Err: ErrUnknownSchema}
	}
	return e.AppendSchema(dst, s, value)
}

// AppendSchema is Append with a schema looked up once, typically at startup
// with ParseVersion and Set.Get, so a wrong event name or version fails
// there instead of on the first message. s must come from the encoder's
// Set; any other schema gives ErrUnknownSchema.
func (e *Encoder) AppendSchema(dst []byte, s *Schema, value any) ([]byte, error) {
	if s == nil {
		return dst, &EncodeError{Err: ErrUnknownSchema}
	}
	fail := func(err error) ([]byte, error) {
		return dst, &EncodeError{EventName: s.EventName, Version: s.Version, Err: err}
	}
	if own, ok := e.set.ByFingerprint(s.Fingerprint); !ok || own != s {
		return fail(ErrUnknownSchema)
	}
	if err := s.avro.checkKeys(value); err != nil {
		return fail(fmt.Errorf("%w %v", ErrUnknownField, err))
	}
	field := e.opts.EventTypeField
	m, isMap := value.(map[string]any)
	if field != "" && isMap {
		if err := checkEventType(m, field, s.EventType); err != nil {
			return fail(fmt.Errorf("%w: %v", ErrEventTypeMismatch, err))
		}
	}

	start := len(dst)
	out := AppendHeader(dst, s.Fingerprint)
	out, err := s.avro.appendEncode(out, value)
	if err != nil {
		return fail(err)
	}
	if field != "" && !isMap {
		// For other Go values (e.g. structs) read the field back from the
		// encoded body: exact for every value type the library accepts.
		decoded, _, err := s.avro.decode(out[start+HeaderLen:])
		if err != nil {
			return fail(err)
		}
		if err := checkEventType(decoded, field, s.EventType); err != nil {
			return fail(fmt.Errorf("%w: %v", ErrEventTypeMismatch, err))
		}
	}
	return out, nil
}

// Decoder reads single-object encoded messages. It is safe for concurrent
// use.
type Decoder struct {
	set  *Set
	opts Options
}

// NewDecoder returns a Decoder for the schemas in set.
func NewDecoder(set *Set, opts Options) *Decoder { return &Decoder{set: set, opts: opts} }

// Decode parses the header, finds the writer schema by fingerprint, and
// decodes the body with exactly that schema. On error it returns nil, nil
// and a *DecodeError whose Reason says why (DESIGN.md Section 8). Values use
// the Go types in DESIGN.md Section 8; union values are the bare branch
// value.
func (d *Decoder) Decode(msg []byte) (*Schema, map[string]any, error) {
	fp, body, err := ParseHeader(msg)
	if err != nil {
		return nil, nil, &DecodeError{Reason: ReasonNotSingleObject, Err: err}
	}
	s, ok := d.set.ByFingerprint(fp)
	if !ok {
		return nil, nil, &DecodeError{Reason: ReasonUnknownFingerprint, Fingerprint: fp}
	}
	value, rest, err := s.avro.decode(body)
	if err != nil {
		return nil, nil, &DecodeError{Reason: ReasonDecodeFailed, Fingerprint: fp, Err: err}
	}
	if len(rest) > 0 {
		plural := "s"
		if len(rest) == 1 {
			plural = ""
		}
		return nil, nil, &DecodeError{Reason: ReasonTrailingBytes, Fingerprint: fp,
			Err: fmt.Errorf("%d trailing byte%s after the value", len(rest), plural)}
	}
	if f := d.opts.EventTypeField; f != "" {
		if err := checkEventType(value, f, s.EventType); err != nil {
			return nil, nil, &DecodeError{Reason: ReasonEventTypeMismatch, Fingerprint: fp, Err: err}
		}
	}
	return s, value, nil
}

// checkEventType reports whether record field holds the schema's eventType.
func checkEventType(record map[string]any, field, want string) error {
	if got, _ := record[field].(string); got != want {
		return fmt.Errorf("field %q is %q, schema eventType is %q", field, record[field], want)
	}
	return nil
}
