//go:build integration

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// TestEndToEnd runs the demo scenario through a real broker:
//
//	docker compose up -d --wait && go test -tags integration ./kafka
//
// Topics and group are unique per run, so reruns do not interfere.
func TestEndToEnd(t *testing.T) {
	brokers := os.Getenv("KAFKA_BROKERS")
	if brokers == "" {
		brokers = "localhost:19092"
	}
	id := strconv.FormatInt(time.Now().UnixNano(), 36)
	cfg := kafkaConfig{
		brokers:  strings.Split(brokers, ","),
		topic:    "orders-it-" + id,
		dlqTopic: "orders-it-" + id + ".dlq",
		group:    "orders-it-" + id,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	msgs, c := demo(t)
	if err := produce(ctx, cfg, msgs); err != nil {
		t.Fatal(err)
	}
	st, err := consume(ctx, cfg, c, len(msgs), io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	// Expected counts come from the scenario itself.
	want := stats{dlq: map[string]int{}}
	var wantDead []demoMessage
	for _, m := range msgs {
		switch m.want {
		case "handle":
			want.handled++
		case "skip":
			want.skipped++
		default:
			want.dlq[m.want]++
			wantDead = append(wantDead, m)
		}
	}
	if st.String() != want.String() {
		t.Fatalf("stats:\n got %s\nwant %s", st, want)
	}

	// The DLQ holds every failed message, byte for byte, with its reason.
	dead := readAll(ctx, t, cfg.brokers, cfg.dlqTopic, len(wantDead))
	for i, r := range dead {
		reason, _ := header(r, hdrReason)
		src, _ := header(r, hdrTopic)
		if reason != wantDead[i].want || src != cfg.topic || !bytes.Equal(r.Value, wantDead[i].value) ||
			string(r.Key) != wantDead[i].key {
			t.Errorf("dlq record %d: reason %q source %q key %q, want %+v", i, reason, src, r.Key, wantDead[i].desc)
		}
	}

	// A restarted consumer in the same group sees nothing new: offsets were
	// committed after the DLQ writes.
	again, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel2()
	st2, err := consume(again, cfg, c, 1, io.Discard)
	if err != context.DeadlineExceeded || st2.total() != 0 {
		t.Fatalf("restart: %v, %s", err, st2)
	}
}

// readAll reads n records from the start of topic (single partition).
func readAll(ctx context.Context, t *testing.T, brokers []string, topic string, n int) []*kgo.Record {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	var out []*kgo.Record
	for len(out) < n {
		f := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("read %s: got %d of %d records: %v", topic, len(out), n, ctx.Err())
		}
		if errs := f.Errors(); len(errs) > 0 {
			t.Fatalf("read %s: %v", topic, errs[0].Err)
		}
		out = append(out, f.Records()...)
	}
	return out
}
