package avroschema

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

// goldenFP and goldenHeader come from the Phase 0 spike: the library's own
// AppendSingleObject output for the OrderPlaced example schema (NOTES.md A3).
// The numeric fingerprint is 0x147736bd7384329a; on the wire it is
// little-endian, so the bytes after C3 01 appear reversed.
const (
	goldenFP     Fingerprint = 0x147736bd7384329a
	goldenHeader             = "c3019a328473bd367714"
)

func TestFingerprintString(t *testing.T) {
	tests := []struct {
		fp   Fingerprint
		want string
	}{
		{0, "0000000000000000"},
		{1, "0000000000000001"},
		{goldenFP, "147736bd7384329a"},
		{^Fingerprint(0), "ffffffffffffffff"},
	}
	for _, tt := range tests {
		if got := tt.fp.String(); got != tt.want {
			t.Errorf("Fingerprint(%#x).String() = %q, want %q", uint64(tt.fp), got, tt.want)
		}
	}
}

func TestAppendHeaderGolden(t *testing.T) {
	got := AppendHeader(nil, goldenFP)
	if hex.EncodeToString(got) != goldenHeader {
		t.Fatalf("AppendHeader = %x, want %s", got, goldenHeader)
	}
	if len(got) != HeaderLen {
		t.Fatalf("len = %d, want %d", len(got), HeaderLen)
	}
}

func TestAppendHeaderAppends(t *testing.T) {
	prefix := []byte("abc")
	got := AppendHeader(prefix, goldenFP)
	if string(got[:3]) != "abc" {
		t.Fatalf("prefix lost: %x", got)
	}
	if hex.EncodeToString(got[3:]) != goldenHeader {
		t.Fatalf("header = %x, want %s", got[3:], goldenHeader)
	}
}

func TestParseHeaderValid(t *testing.T) {
	body := []byte{0x01, 0x02, 0x03}
	msg := append(AppendHeader(nil, goldenFP), body...)
	fp, gotBody, err := ParseHeader(msg)
	if err != nil {
		t.Fatalf("ParseHeader: %v", err)
	}
	if fp != goldenFP {
		t.Errorf("fp = %v, want %v", fp, goldenFP)
	}
	if !bytes.Equal(gotBody, body) {
		t.Errorf("body = %x, want %x", gotBody, body)
	}
}

func TestParseHeaderEmptyBody(t *testing.T) {
	// A header with no body is a valid header; whether an empty body decodes
	// is the codec's concern, not the header's.
	fp, body, err := ParseHeader(AppendHeader(nil, goldenFP))
	if err != nil {
		t.Fatalf("ParseHeader: %v", err)
	}
	if fp != goldenFP || len(body) != 0 {
		t.Fatalf("fp=%v body=%x", fp, body)
	}
}

func TestParseHeaderInvalid(t *testing.T) {
	valid := AppendHeader(nil, goldenFP)
	tests := []struct {
		name string
		msg  []byte
	}{
		{"nil", nil},
		{"empty (tombstone)", []byte{}},
		{"one byte", []byte{0xC3}},
		{"marker only", []byte{0xC3, 0x01}},
		{"nine bytes", valid[:9]},
		{"wrong first byte", append([]byte{0xC2}, valid[1:]...)},
		{"wrong second byte", append([]byte{0xC3, 0x02}, valid[2:]...)},
		{"bare avro", []byte{0x06, 'a', 'b', 'c', 0, 0, 0, 0, 0, 0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fp, body, err := ParseHeader(tt.msg)
			if !errors.Is(err, ErrNotSingleObject) {
				t.Fatalf("err = %v, want ErrNotSingleObject", err)
			}
			if fp != 0 || body != nil {
				t.Fatalf("on error want zero fp and nil body, got %v %x", fp, body)
			}
		})
	}
}

func TestParseHeaderBodyAliasesInput(t *testing.T) {
	// The returned body is a sub-slice of msg (no copy): documented behavior.
	msg := append(AppendHeader(nil, goldenFP), 0xAA)
	_, body, err := ParseHeader(msg)
	if err != nil {
		t.Fatal(err)
	}
	if &body[0] != &msg[HeaderLen] {
		t.Fatal("body does not alias msg")
	}
}

func FuzzParseHeader(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0xC3, 0x01})
	f.Add(AppendHeader(nil, goldenFP))
	f.Add(append(AppendHeader(nil, goldenFP), 1, 2, 3))
	f.Fuzz(func(t *testing.T, msg []byte) {
		fp, body, err := ParseHeader(msg)
		if err != nil {
			if !errors.Is(err, ErrNotSingleObject) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		// Round trip: header + body must reproduce the input exactly.
		again := append(AppendHeader(nil, fp), body...)
		if !bytes.Equal(again, msg) {
			t.Fatalf("round trip mismatch: %x vs %x", again, msg)
		}
	})
}
