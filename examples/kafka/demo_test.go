package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
)

// These tests need no broker. The integration test (build tag
// "integration") runs the same scenario through Redpanda.

func TestSchemasMatchKit(t *testing.T) {
	kit := os.DirFS(filepath.Join("..", "schema-repo", "schemas"))
	embedded, err := fs.Sub(schemaFS, "schemas")
	if err != nil {
		t.Fatal(err)
	}
	if a, b := readTree(t, kit), readTree(t, embedded); !reflect.DeepEqual(a, b) {
		t.Fatalf("examples/kafka/schemas differs from examples/schema-repo/schemas; copy the kit's schemas again")
	}
}

func readTree(t *testing.T, fsys fs.FS) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		files[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestScenario checks each demo message gets the expected action: the
// demo's claims are proven here, not only printed.
func TestScenario(t *testing.T) {
	msgs, c := demo(t)
	for _, m := range msgs {
		if got := label(c.classify(m.value)); got != m.want {
			t.Errorf("%s: got %s, want %s", m.desc, got, m.want)
		}
	}
}

func TestHandledValues(t *testing.T) {
	msgs, c := demo(t)
	o := c.classify(msgs[1].value)
	if o.action != actHandle || o.schema.Version.String() != "1.1" || o.value["note"] != "gift" {
		t.Fatalf("got %+v", o)
	}
}

func TestDLQRecord(t *testing.T) {
	msgs, c := demo(t)
	src := &kgo.Record{
		Topic: "orders", Partition: 2, Offset: 41, Key: []byte("o-3"), Value: msgs[3].value,
		Headers: []kgo.RecordHeader{{Key: "trace-id", Value: []byte("t-1")}},
	}
	r := dlqRecord("orders.dlq", src, c.classify(src.Value))

	if r.Topic != "orders.dlq" || !bytes.Equal(r.Key, src.Key) || !bytes.Equal(r.Value, src.Value) {
		t.Fatalf("key or value changed: %+v", r)
	}
	want := map[string]string{
		"trace-id": "t-1", hdrReason: "unknown_fingerprint",
		hdrTopic: "orders", hdrPartition: "2", hdrOffset: "41",
	}
	for k, v := range want {
		if got, err := header(r, k); err != nil || got != v {
			t.Errorf("header %s = %q, %v; want %q", k, got, err, v)
		}
	}
	if e, _ := header(r, hdrError); !strings.Contains(e, "unknown_fingerprint") {
		t.Errorf("error header %q", e)
	}
	if len(src.Headers) != 1 {
		t.Error("source record headers were modified")
	}
}

func TestStatsString(t *testing.T) {
	s := stats{handled: 2, skipped: 1, dlq: map[string]int{"trailing_bytes": 1, "decode_failed": 2}}
	want := "handled 2, skipped 1, dlq 3\n  dlq{reason=decode_failed} 2\n  dlq{reason=trailing_bytes} 1"
	if s.String() != want || s.total() != 6 {
		t.Fatalf("got %q (total %d)", s.String(), s.total())
	}
}

func TestUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"a", "b"}, &out, &errOut); code != 2 {
		t.Errorf("two modes: code %d", code)
	}
	if code := run([]string{"bogus"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "unknown mode") {
		t.Errorf("bogus mode: code %d, %s", code, errOut.String())
	}
}

func demo(t *testing.T) ([]demoMessage, *consumer) {
	t.Helper()
	producer, err := loadProducerBundle()
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := scenario(producer)
	if err != nil {
		t.Fatal(err)
	}
	set, err := loadBundle()
	if err != nil {
		t.Fatal(err)
	}
	return msgs, newConsumer(set, "OrderPlaced")
}

// label maps an outcome to the demoMessage.want vocabulary.
func label(o outcome) string {
	switch o.action {
	case actHandle:
		return "handle"
	case actSkip:
		return "skip"
	}
	return o.reason.String()
}
