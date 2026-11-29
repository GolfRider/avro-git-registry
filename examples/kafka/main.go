// Command kafka is the avro-git-registry demo on Kafka (Redpanda): a
// producer sends good and bad messages, a consumer decodes them by
// fingerprint and routes failures to a DLQ topic with their Reason.
//
// Usage:
//
//	go run ./kafka [flags] [run|produce|consume]
//
// "run" (the default) produces the demo messages, then consumes them.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("kafka", flag.ContinueOnError)
	fl.SetOutput(stderr)
	brokers := fl.String("brokers", "localhost:19092", "comma-separated seed brokers")
	topic := fl.String("topic", "orders", "source topic")
	dlq := fl.String("dlq", "orders.dlq", "dead-letter topic")
	group := fl.String("group", "orders-demo", "consumer group")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	mode := "run"
	if fl.NArg() > 1 {
		fmt.Fprintln(stderr, "usage: kafka [flags] [run|produce|consume]")
		return 2
	}
	if fl.NArg() == 1 {
		mode = fl.Arg(0)
	}
	cfg := kafkaConfig{brokers: strings.Split(*brokers, ","), topic: *topic, dlqTopic: *dlq, group: *group}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := runMode(ctx, mode, cfg, stdout); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func runMode(ctx context.Context, mode string, cfg kafkaConfig, out io.Writer) error {
	switch mode {
	case "run", "produce", "consume":
	default:
		return fmt.Errorf("unknown mode %q (want run, produce or consume)", mode)
	}

	var msgs []demoMessage
	if mode != "consume" {
		producerSet, err := loadProducerBundle()
		if err != nil {
			return err
		}
		if msgs, err = scenario(producerSet); err != nil {
			return err
		}
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := produce(pctx, cfg, msgs); err != nil {
			return err
		}
		fmt.Fprintf(out, "produced %d messages to %s\n", len(msgs), cfg.topic)
		for _, m := range msgs {
			fmt.Fprintf(out, "  %-52s expect %s\n", m.desc, m.want)
		}
		if mode == "produce" {
			return nil
		}
	}

	set, err := loadBundle()
	if err != nil {
		return err
	}
	c := newConsumer(set, "OrderPlaced")
	cctx := ctx
	if mode == "run" {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	fmt.Fprintf(out, "\nconsuming %s (group %s), DLQ %s\n", cfg.topic, cfg.group, cfg.dlqTopic)
	st, err := consume(cctx, cfg, c, len(msgs), out) // len 0 in consume mode: run until Ctrl-C
	fmt.Fprintf(out, "\n%s\n", st)
	if err != nil && !(mode == "consume" && ctx.Err() != nil) {
		return err
	}
	return nil
}
