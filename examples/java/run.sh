#!/usr/bin/env bash
# Runs VectorCheck.java against testdata/vectors with plain Apache Avro.
# Needs Java 17+ and curl. Jars are downloaded once into .jars/ and checked
# against pinned SHA-256 sums.
set -euo pipefail
cd "$(dirname "$0")"

M=https://repo1.maven.org/maven2
JARS=(
  "org/apache/avro/avro/1.12.2/avro-1.12.2.jar"
  "com/fasterxml/jackson/core/jackson-core/2.22.1/jackson-core-2.22.1.jar"
  "com/fasterxml/jackson/core/jackson-databind/2.22.1/jackson-databind-2.22.1.jar"
  "com/fasterxml/jackson/core/jackson-annotations/2.22/jackson-annotations-2.22.jar"
  "org/slf4j/slf4j-api/2.0.18/slf4j-api-2.0.18.jar"
)

mkdir -p .jars
for j in "${JARS[@]}"; do
  f=".jars/$(basename "$j")"
  [ -f "$f" ] || curl -fsSL "$M/$j" -o "$f"
done
shasum -a 256 -c jars.sha256 >/dev/null || { echo "jar checksum mismatch" >&2; exit 2; }

exec java -Dslf4j.internal.verbosity=ERROR -cp ".jars/*" VectorCheck.java "${1:-../../testdata/vectors}"
