package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// kafkaConfig names the broker, topics and consumer group.
type kafkaConfig struct {
	brokers  []string
	topic    string
	dlqTopic string
	group    string
}

// DLQ headers added to a dead-lettered record. The value and key are kept
// byte for byte, so a record can be replayed to the source topic as is.
const (
	hdrReason    = "dlq-reason" // Reason string, e.g. "unknown_fingerprint"
	hdrError     = "dlq-error"
	hdrTopic     = "dlq-source-topic"
	hdrPartition = "dlq-source-partition"
	hdrOffset    = "dlq-source-offset"
)

// produce sends the demo messages and waits until the broker has them.
func produce(ctx context.Context, cfg kafkaConfig, msgs []demoMessage) error {
	cl, err := kgo.NewClient(kgo.SeedBrokers(cfg.brokers...), kgo.AllowAutoTopicCreation())
	if err != nil {
		return err
	}
	defer cl.Close()

	recs := make([]*kgo.Record, len(msgs))
	for i, m := range msgs {
		recs[i] = &kgo.Record{Topic: cfg.topic, Key: []byte(m.key), Value: m.value}
	}
	if err := cl.ProduceSync(ctx, recs...).FirstErr(); err != nil {
		return fmt.Errorf("produce: %w", err)
	}
	return nil
}

// stats counts what the consumer did. dlq is keyed by Reason string, which
// is also the label a real service would put on its metric.
type stats struct {
	handled, skipped int
	dlq              map[string]int
}

func (s stats) total() int {
	n := s.handled + s.skipped
	for _, c := range s.dlq {
		n += c
	}
	return n
}

// String prints the counters in a fixed order.
func (s stats) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "handled %d, skipped %d, dlq %d", s.handled, s.skipped, s.total()-s.handled-s.skipped)
	reasons := make([]string, 0, len(s.dlq))
	for r := range s.dlq {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	for _, r := range reasons {
		fmt.Fprintf(&b, "\n  dlq{reason=%s} %d", r, s.dlq[r])
	}
	return b.String()
}

// consume reads cfg.topic as a member of cfg.group until it has seen
// stopAfter records (0: until ctx ends). Delivery is at least once: offsets
// are committed only after the batch's DLQ records are safely written.
func consume(ctx context.Context, cfg kafkaConfig, c *consumer, stopAfter int, log io.Writer) (stats, error) {
	st := stats{dlq: map[string]int{}}
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.brokers...),
		kgo.ConsumerGroup(cfg.group),
		kgo.ConsumeTopics(cfg.topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(), // no rebalance between poll and commit
		kgo.AllowAutoTopicCreation(),
		kgo.FetchMaxWait(500*time.Millisecond),
	)
	if err != nil {
		return st, err
	}
	// With BlockRebalanceOnPoll, a plain Close after an early return would
	// wait forever to leave the group.
	defer cl.CloseAllowingRebalance()

	for stopAfter == 0 || st.total() < stopAfter {
		fetches := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			return st, fmt.Errorf("fetch %s/%d: %w", errs[0].Topic, errs[0].Partition, errs[0].Err)
		}

		var dead []*kgo.Record
		fetches.EachRecord(func(r *kgo.Record) {
			o := c.classify(r.Value)
			switch o.action {
			case actHandle:
				st.handled++
				fmt.Fprintf(log, "handled  %s %s  orderId=%v\n", o.schema.EventName, o.schema.Version, o.value["orderId"])
			case actSkip:
				st.skipped++
				fmt.Fprintf(log, "skipped  %s %s  (not handled here)\n", o.schema.EventName, o.schema.Version)
			case actDLQ:
				st.dlq[o.reason.String()]++
				fmt.Fprintf(log, "dlq      %-19s  partition %d offset %d\n", o.reason, r.Partition, r.Offset)
				dead = append(dead, dlqRecord(cfg.dlqTopic, r, o))
			}
		})

		if len(dead) > 0 {
			if err := cl.ProduceSync(ctx, dead...).FirstErr(); err != nil {
				return st, fmt.Errorf("write to DLQ: %w", err) // not committed: redelivered on restart
			}
		}
		if err := cl.CommitUncommittedOffsets(ctx); err != nil {
			return st, fmt.Errorf("commit: %w", err)
		}
		cl.AllowRebalance()
	}
	return st, nil
}

// dlqRecord copies r to the DLQ topic with the reason and source position
// as headers.
func dlqRecord(dlqTopic string, r *kgo.Record, o outcome) *kgo.Record {
	errText := ""
	if o.err != nil {
		errText = o.err.Error()
	}
	headers := append([]kgo.RecordHeader(nil), r.Headers...)
	headers = append(headers,
		kgo.RecordHeader{Key: hdrReason, Value: []byte(o.reason.String())},
		kgo.RecordHeader{Key: hdrError, Value: []byte(errText)},
		kgo.RecordHeader{Key: hdrTopic, Value: []byte(r.Topic)},
		kgo.RecordHeader{Key: hdrPartition, Value: []byte(strconv.FormatInt(int64(r.Partition), 10))},
		kgo.RecordHeader{Key: hdrOffset, Value: []byte(strconv.FormatInt(r.Offset, 10))},
	)
	return &kgo.Record{Topic: dlqTopic, Key: r.Key, Value: r.Value, Headers: headers}
}

// header returns the value of the first header named key.
func header(r *kgo.Record, key string) (string, error) {
	for _, h := range r.Headers {
		if h.Key == key {
			return string(h.Value), nil
		}
	}
	return "", errors.New("no header " + key)
}
