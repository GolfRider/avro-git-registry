// Command avro-git-registry validates a Git-managed Avro schema repository.
//
// Usage:
//
//	avro-git-registry check [--config file] <schema-root>
//	avro-git-registry diff  [--config file] <prev.avsc> <next.avsc>
//	avro-git-registry fingerprint <file.avsc>...
//
// Exit codes: 0 success, 1 validation failure, 2 usage or I/O error.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/GolfRider/avro-git-registry/avroschema"
)

const (
	exitOK      = 0
	exitInvalid = 1
	exitUsage   = 2
)

const usage = `usage:
  avro-git-registry check [--config file] <schema-root>
      Validate every schema under <schema-root>. Prints one line per
      violation: RULE  path  message.

  avro-git-registry diff [--config file] <prev.avsc> <next.avsc>
      Check that <next> is a valid next minor of <prev> (append-only:
      only new fields with defaults, at the end).

  avro-git-registry fingerprint <file.avsc>...
      Print one line per file: fingerprint (16 hex digits of the uint64),
      single-object header (hex), path.

exit codes: 0 success, 1 validation failure, 2 usage or I/O error
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the CLI and returns the exit code. It is separate from main
// so tests can call it.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "diff":
		return runDiff(args[1:], stdout, stderr)
	case "fingerprint":
		return runFingerprint(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stderr, usage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return exitUsage
	}
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("check", flag.ContinueOnError)
	fl.SetOutput(stderr)
	configPath := fl.String("config", "", "JSON config file (namespacePrefix, eventTypeAttribute, envelope)")
	if err := fl.Parse(args); err != nil {
		return exitUsage
	}
	if fl.NArg() != 1 {
		fmt.Fprintf(stderr, "check: want exactly one <schema-root>\n\n%s", usage)
		return exitUsage
	}
	root := fl.Arg(0)

	cfg, err := readConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "check: %v\n", err)
		return exitUsage
	}
	if fi, err := os.Stat(root); err != nil {
		fmt.Fprintf(stderr, "check: %v\n", err)
		return exitUsage
	} else if !fi.IsDir() {
		fmt.Fprintf(stderr, "check: %s is not a directory\n", root)
		return exitUsage
	}

	set, err := avroschema.Load(os.DirFS(root), cfg)
	var le *avroschema.LoadError
	switch {
	case errors.As(err, &le):
		for _, v := range le.Violations {
			fmt.Fprintln(stdout, v.String())
		}
		return exitInvalid
	case err != nil:
		fmt.Fprintf(stderr, "check: %v\n", err)
		return exitUsage
	}
	n := len(set.All())
	plural := "s"
	if n == 1 {
		plural = ""
	}
	fmt.Fprintf(stdout, "ok: %d schema%s\n", n, plural)
	return exitOK
}

func runDiff(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("diff", flag.ContinueOnError)
	fl.SetOutput(stderr)
	configPath := fl.String("config", "", "JSON config file (for eventTypeAttribute)")
	if err := fl.Parse(args); err != nil {
		return exitUsage
	}
	if fl.NArg() != 2 {
		fmt.Fprintf(stderr, "diff: want <prev.avsc> <next.avsc>\n\n%s", usage)
		return exitUsage
	}
	cfg, err := readConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "diff: %v\n", err)
		return exitUsage
	}
	var schemas [2]*avroschema.Schema
	invalid := false
	for i, path := range fl.Args() {
		raw, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "diff: %v\n", err)
			return exitUsage
		}
		s, err := avroschema.ParseSchema(raw, cfg)
		if err != nil {
			fmt.Fprintln(stdout, avroschema.Violation{Rule: "L3", Path: path, Msg: err.Error()}.String())
			invalid = true
			continue
		}
		s.Path = path
		schemas[i] = s
	}
	if invalid {
		return exitInvalid
	}
	vs := avroschema.CheckAppendOnly(schemas[0], schemas[1])
	for _, v := range vs {
		fmt.Fprintln(stdout, v.String())
	}
	if len(vs) > 0 {
		return exitInvalid
	}
	fmt.Fprintf(stdout, "ok: %s is a valid append-only evolution of %s\n", fl.Arg(1), fl.Arg(0))
	return exitOK
}

func runFingerprint(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "fingerprint: want at least one <file.avsc>\n\n%s", usage)
		return exitUsage
	}
	code := exitOK
	for _, path := range args {
		raw, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "fingerprint: %v\n", err)
			return exitUsage
		}
		s, err := avroschema.ParseSchema(raw, avroschema.Config{})
		if err != nil {
			fmt.Fprintln(stdout, avroschema.Violation{Rule: "L3", Path: path, Msg: err.Error()}.String())
			code = exitInvalid
			continue
		}
		fmt.Fprintf(stdout, "%s  %x  %s\n", s.Fingerprint, avroschema.AppendHeader(nil, s.Fingerprint), path)
	}
	return code
}

// readConfig reads a JSON config file. Unknown keys are an error, so a typo
// never silently disables a rule.
func readConfig(path string) (avroschema.Config, error) {
	var cfg avroschema.Config
	if path == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	if dec.More() {
		return cfg, fmt.Errorf("config %s: trailing data after JSON object", path)
	}
	return cfg, nil
}
