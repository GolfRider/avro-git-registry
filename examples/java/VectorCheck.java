import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.nio.ByteBuffer;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.List;
import java.util.stream.Stream;
import org.apache.avro.Schema;
import org.apache.avro.SchemaNormalization;
import org.apache.avro.generic.GenericData;
import org.apache.avro.generic.GenericDatumReader;
import org.apache.avro.generic.GenericRecord;
import org.apache.avro.io.DecoderFactory;
import org.apache.avro.message.BinaryMessageDecoder;
import org.apache.avro.message.BinaryMessageEncoder;

/**
 * Proves that plain Apache Avro (Java) matches the Go library byte for byte.
 * For each testdata/vectors/*.json file it checks, with no avro-git-registry
 * code involved:
 *   1. the Parsing Canonical Form and the CRC-64-AVRO fingerprint;
 *   2. encode: the value (Avro JSON encoding) becomes exactly message_hex;
 *   3. decode: message_hex becomes the same value.
 */
public class VectorCheck {
  public static void main(String[] args) throws Exception {
    Path dir = Path.of(args.length > 0 ? args[0] : "../../testdata/vectors");
    List<Path> files;
    try (Stream<Path> s = Files.list(dir)) {
      files = s.filter(p -> p.toString().endsWith(".json")).sorted().toList();
    }
    if (files.isEmpty()) {
      System.err.println("no vectors in " + dir);
      System.exit(2);
    }
    ObjectMapper json = new ObjectMapper();
    int failed = 0;
    for (Path p : files) {
      List<String> problems = check(json.readTree(p.toFile()));
      System.out.println((problems.isEmpty() ? "ok    " : "FAIL  ") + p.getFileName());
      problems.forEach(m -> System.out.println("      " + m));
      if (!problems.isEmpty()) failed++;
    }
    System.out.printf("%d of %d vectors match%n", files.size() - failed, files.size());
    System.exit(failed == 0 ? 0 : 1);
  }

  static List<String> check(JsonNode v) throws Exception {
    List<String> problems = new ArrayList<>();
    Schema schema = new Schema.Parser().parse(v.get("schema").toString());

    expect(problems, "canonical form", v.get("canonical").asText(), SchemaNormalization.toParsingForm(schema));
    expect(problems, "fingerprint", v.get("fingerprint_long").asText(),
        Long.toString(SchemaNormalization.parsingFingerprint64(schema)));

    // Encode: Avro JSON value -> single-object message.
    GenericRecord value = new GenericDatumReader<GenericRecord>(schema)
        .read(null, DecoderFactory.get().jsonDecoder(schema, v.get("value").toString()));
    ByteBuffer encoded = new BinaryMessageEncoder<GenericRecord>(GenericData.get(), schema).encode(value);
    byte[] got = new byte[encoded.remaining()];
    encoded.get(got);
    String wantHex = v.get("message_hex").asText();
    expect(problems, "encoded message", wantHex, HexFormat.of().formatHex(got));

    // Decode: committed message -> the same value.
    GenericRecord decoded = new BinaryMessageDecoder<GenericRecord>(GenericData.get(), schema)
        .decode(HexFormat.of().parseHex(wantHex));
    expect(problems, "decoded value", value.toString(), decoded.toString());
    if (!value.equals(decoded)) problems.add("decoded value is not equal to the encoded one");
    return problems;
  }

  static void expect(List<String> problems, String what, String want, String got) {
    if (!want.equals(got)) problems.add(what + ":\n        want " + want + "\n        got  " + got);
  }
}
