# Java interoperability check

Proves that **plain Apache Avro for Java** (no code from this project)
produces and reads exactly the same messages as the Go library.

```sh
cd examples/java
./run.sh        # Java 17+ and curl; downloads 5 pinned jars once (SHA-256 checked)
```

```
ok    complex.json
ok    logical.json
ok    primitives.json
ok    recursive.json
ok    unions.json
5 of 5 vectors match
```

For each [test vector](../../testdata/vectors), `VectorCheck.java` checks:

1. the Parsing Canonical Form and the fingerprint
   (`SchemaNormalization.parsingFingerprint64`);
2. **encode**: the value, in Avro's JSON encoding, becomes exactly the
   committed message bytes (`BinaryMessageEncoder`);
3. **decode**: the committed bytes become the same value
   (`BinaryMessageDecoder`).

In short, a Java producer using `BinaryMessageEncoder` and a Go consumer using
this library (or the other way round) need nothing else to work together.
Other languages can use the same vectors to prove their implementation.

Versions: Apache Avro 1.12.2, Jackson 2.22.1, SLF4J 2.0.18 (see `run.sh`
and `jars.sha256`).
