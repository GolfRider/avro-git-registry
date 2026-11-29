# Apache Avro normalization test vectors

`schema-tests.txt` is copied verbatim (unmodified) from the Apache Avro
project, licensed under the Apache License 2.0 (see the header inside the file).

- Source: https://github.com/apache/avro/blob/a3355d0826faf583fb704b16d8bf9df3d501a689/share/test/data/schema-tests.txt
- Repo commit (main at copy time): `a3355d0826faf583fb704b16d8bf9df3d501a689`
- Last commit that touched the file: `70260919426f89825ca148f5ee815f3b2cf4764d` (2019-06-20)
- Copied: 2026-11-28
- SHA-256 of this copy: `ad4c546db9f4bbf1b206349331c03534229bf9e21a526f0b815c4f072f586486`

Format: cases start with `// NNN`. Each case has `<<INPUT`, `<<canonical` and
optionally `<<fingerprint` (signed decimal Java `long`; convert with
`uint64(int64(v))`). A value is either on the same line (`<<KEY value`) or a
heredoc: `<<KEY` on its own line, then lines up to a line that is exactly `KEY`.

To refresh: download the file at a newer commit, replace it, update this
README, and run `go test ./avroschema`.
