// Package avroschema enforces versioned Avro schemas without a central
// registry. Schemas live as files in Git, every message carries its schema
// fingerprint (Avro single-object encoding), and consumers decode each
// message with the exact writer schema.
//
// The package works on []byte only and never imports a messaging client.
package avroschema

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
)

// This file uses the standard library only (DESIGN.md Section 4).

// HeaderLen is the length of the single-object encoding header: the two
// marker bytes C3 01 followed by the 8-byte fingerprint.
const HeaderLen = 10

// Marker bytes of Avro single-object encoding, version 1.
const (
	marker0 = 0xC3
	marker1 = 0x01
)

// Fingerprint is the CRC-64-AVRO (Rabin) fingerprint of a schema's Parsing
// Canonical Form, as a number. On the wire it is written little-endian.
type Fingerprint uint64

// String returns the fingerprint as 16 lowercase hex digits of the number
// (most significant digit first). Note that this is not the order of the
// bytes on the wire, which are little-endian.
func (f Fingerprint) String() string {
	s := strconv.FormatUint(uint64(f), 16)
	const zeros = "0000000000000000"
	return zeros[:16-len(s)] + s
}

// ErrNotSingleObject reports that a message is not Avro single-object
// encoded: it is shorter than HeaderLen or does not start with C3 01.
// Errors returned by ParseHeader wrap it; test with errors.Is.
var ErrNotSingleObject = errors.New("avroschema: not a single-object encoded message")

// AppendHeader appends the single-object header for fp to dst and returns
// the extended slice. The fingerprint is written little-endian, as the Avro
// specification requires.
func AppendHeader(dst []byte, fp Fingerprint) []byte {
	dst = append(dst, marker0, marker1)
	return binary.LittleEndian.AppendUint64(dst, uint64(fp))
}

// ParseHeader splits a single-object encoded message into its fingerprint
// and body. The body is a sub-slice of msg, not a copy. On error it returns
// a zero fingerprint, a nil body and an error wrapping ErrNotSingleObject.
// An empty message (for example a Kafka tombstone) is an error.
func ParseHeader(msg []byte) (fp Fingerprint, body []byte, err error) {
	if len(msg) < HeaderLen {
		return 0, nil, fmt.Errorf("%w: %d bytes, need at least %d", ErrNotSingleObject, len(msg), HeaderLen)
	}
	if msg[0] != marker0 || msg[1] != marker1 {
		return 0, nil, fmt.Errorf("%w: marker %02x %02x, want c3 01", ErrNotSingleObject, msg[0], msg[1])
	}
	return Fingerprint(binary.LittleEndian.Uint64(msg[2:HeaderLen])), msg[HeaderLen:], nil
}
