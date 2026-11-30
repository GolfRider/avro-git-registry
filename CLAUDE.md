# Project: avro-git-registry (Go)

Module: `github.com/GolfRider/avro-git-registry`. CLI binary: `avro-git-registry`.

Go library + CLI: Avro schemas versioned in Git, Avro single-object encoding
(fingerprint in every message), load-time and run-time enforcement, no
central schema registry.

The full spec is `docs/DESIGN.md`. It is the source of truth.
Read the section for the current phase before writing any code.
If the code and the spec disagree, stop and ask me. Do not silently change either.

## Current phase
v1 complete (phases 0–6, released as v0.1.0). Next: optional "Later" items (DESIGN.md Section 12). I update this line when a phase is done.

## How we work
- One phase at a time (see DESIGN.md Section 12). Do not start the next phase
  until I say so.
- Start every phase with a plan: files to add, tests to write, open questions.
  Wait for my approval before editing code.
- Tests first: write the failing tests for a rule, then the code.
- Keep changes small. No unrelated refactors.
- When a phase is done: run all checks, then give me (1) a summary of what was
  built, (2) the key design decisions in plain words, explaining why, and
  (3) a suggested commit message. Commit only when I say yes.
- If something in the spec looks wrong or unclear, say so and propose a fix.
  Do not guess.
- I am the author of this project. Explain anything non-obvious so that I
  understand every line.

## Commands
- Build: `go build ./...`
- Test: `go test -race ./...`
- Vet: `go vet ./...`
- Format check: `gofmt -l .` (must print nothing)
- Static analysis (if installed): `staticcheck ./...`
- Fuzz smoke: `go test -run=^$ -fuzz=FuzzParseHeader -fuzztime=30s ./avroschema`

All of Build, Test, Vet and Format must pass before you report a phase done.

## Code rules
- Only `avroschema/avro.go` may import the Avro library. Every other file
  calls the unexported wrapper functions in `avro.go`.
- `avroschema/header.go` uses the standard library only.
- Keep the library in the single package `avroschema`. Do not create new
  packages without asking me.
- Do not add a dependency without asking me first.
- The library is transport-agnostic: it works on `[]byte` and never imports
  a messaging client (Kafka, NATS or other). Only `examples/` may.
- Library code must never panic on input data. Return errors.
- Wrap errors with `%w`. Use typed errors that work with `errors.As`.
- No global mutable state. Loaded schema sets are immutable.
- Deterministic output: sort anything shown to users.
- Doc comment on every exported identifier.
- Fingerprint byte order: numeric `uint64`, little-endian on the wire. Never
  write `hash.Sum()` bytes to the wire directly.
- Clean-room code: written from scratch. Never paste code from elsewhere.

## Layout
- `avroschema/` the whole library (one package): `header.go` SOE header,
  `load.go` load + validate, `compat.go` evolution policy, `codec.go`
  encode/decode, `avro.go` Avro library wrapper.
- `cmd/avro-git-registry/` CLI. `testdata/` fixtures and golden vectors.
- `examples/` separate Go module; `examples/kafka/` is the v1 demo. `docs/` spec and notes.
- Record findings, benchmark numbers and surprises in `docs/NOTES.md`.