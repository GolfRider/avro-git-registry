package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree creates files under a temp dir and returns its path.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, body := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func runCLI(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

const okSchema = `{"type":"record","name":"OrderPlaced","namespace":"com.ex.v1","eventType":"ORDER.PLACED","fields":[{"name":"id","type":"string"}]}`

func TestCheckOK(t *testing.T) {
	root := writeTree(t, map[string]string{"orders/OrderPlaced/OrderPlaced-1.0.avsc": okSchema})
	code, out, errOut := runCLI("check", root)
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, "ok: 1 schema") {
		t.Errorf("stdout = %q", out)
	}
}

func TestCheckViolations(t *testing.T) {
	root := writeTree(t, map[string]string{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc": strings.Replace(okSchema, "com.ex.v1", "com.ex.v2", 1),
		"orders/notes.txt":                        "x",
	})
	code, out, _ := runCLI("check", root)
	if code != 1 {
		t.Fatalf("code = %d, want 1; out=%q", code, out)
	}
	want := "L5  orders/OrderPlaced/OrderPlaced-1.0.avsc  namespace \"com.ex.v2\" must be <namespace>.v1\n" +
		"L12  orders/notes.txt  unexpected file: only .avsc schemas, .retired markers and .md files are allowed\n"
	if out != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", out, want)
	}
}

func TestCheckConfig(t *testing.T) {
	cfgDir := writeTree(t, map[string]string{
		"ok.json":      `{"namespacePrefix":"com.ex"}`,
		"strict.json":  `{"namespacePrefix":"org.other"}`,
		"unknown.json": `{"namespacePrefx":"com.ex"}`,
		"bad.json":     `{"envelope":[{"name":"a","type":"nope"}]}`,
	})
	cfg := func(n string) string { return filepath.Join(cfgDir, n) }
	root := writeTree(t, map[string]string{"orders/OrderPlaced/OrderPlaced-1.0.avsc": okSchema})

	if code, out, errOut := runCLI("check", "--config", cfg("ok.json"), root); code != 0 {
		t.Errorf("ok config: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, _ := runCLI("check", "--config", cfg("strict.json"), root); code != 1 || !strings.Contains(out, "L5") {
		t.Errorf("strict config: code=%d out=%q", code, out)
	}
	if code, _, errOut := runCLI("check", "--config", cfg("unknown.json"), root); code != 2 || !strings.Contains(errOut, "namespacePrefx") {
		t.Errorf("unknown key: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI("check", "--config", cfg("bad.json"), root); code != 2 || !strings.Contains(errOut, "invalid config") {
		t.Errorf("bad config: code=%d err=%q", code, errOut)
	}
	if code, _, _ := runCLI("check", "--config", cfg("missing.json"), root); code != 2 {
		t.Errorf("missing config: code=%d", code)
	}
}

func TestUsageErrors(t *testing.T) {
	tests := [][]string{
		{},
		{"nope"},
		{"check"},
		{"check", "a", "b"},
		{"check", "--bogus", "x"},
		{"check", filepath.Join(t.TempDir(), "does-not-exist")},
	}
	for _, args := range tests {
		code, _, errOut := runCLI(args...)
		if code != 2 {
			t.Errorf("%v: code = %d, want 2 (stderr %q)", args, code, errOut)
		}
		if errOut == "" {
			t.Errorf("%v: no message on stderr", args)
		}
	}
}

func TestCheckRootIsFile(t *testing.T) {
	root := writeTree(t, map[string]string{"f.txt": "x"})
	if code, _, _ := runCLI("check", filepath.Join(root, "f.txt")); code != 2 {
		t.Errorf("code = %d, want 2", code)
	}
}

func TestHelp(t *testing.T) {
	code, _, errOut := runCLI("help")
	if code != 0 || !strings.Contains(errOut, "check") {
		t.Errorf("help: code=%d err=%q", code, errOut)
	}
}

func TestDiff(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"v0.avsc":   okSchema,
		"v1.avsc":   strings.Replace(okSchema, `"type":"string"}]`, `"type":"string"},{"name":"qty","type":"int","default":0}]`, 1),
		"bad.avsc":  strings.Replace(okSchema, `"type":"string"}]`, `"type":"long"}]`, 1),
		"junk.avsc": `{`,
	})
	p := func(n string) string { return filepath.Join(dir, n) }

	code, out, errOut := runCLI("diff", p("v0.avsc"), p("v1.avsc"))
	if code != 0 || !strings.Contains(out, "ok:") {
		t.Errorf("valid: code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, _ = runCLI("diff", p("v0.avsc"), p("bad.avsc"))
	want := "C3  " + p("bad.avsc") + `  field "id" changed: was {"name":"id","type":"string"}, now {"name":"id","type":"long"}` + "\n"
	if code != 1 || out != want {
		t.Errorf("invalid: code=%d out=%q\nwant %q", code, out, want)
	}
	code, out, _ = runCLI("diff", p("v0.avsc"), p("junk.avsc"))
	if code != 1 || !strings.HasPrefix(out, "L3  "+p("junk.avsc")) {
		t.Errorf("unparsable: code=%d out=%q", code, out)
	}
	for _, args := range [][]string{
		{"diff"},
		{"diff", p("v0.avsc")},
		{"diff", p("v0.avsc"), p("missing.avsc")},
	} {
		if code, _, errOut := runCLI(args...); code != 2 || errOut == "" {
			t.Errorf("%v: code=%d err=%q", args, code, errOut)
		}
	}
}

func TestFingerprint(t *testing.T) {
	// The OrderPlaced example from the Phase 0 spike (NOTES.md A3).
	spike := `{"type":"record","name":"OrderPlaced","namespace":"com.example.orders.v1","eventType":"ORDER.PLACED","doc":"top doc","fields":[
		{"name":"orderId","type":"string","doc":"id"},{"name":"qty","type":"int"},{"name":"total","type":"long"},
		{"name":"ts","type":{"type":"long","logicalType":"timestamp-millis"}},
		{"name":"note","type":["null","string"],"default":null,"aliases":["n"]}]}`
	dir := writeTree(t, map[string]string{"a.avsc": spike, "b.avsc": okSchema, "junk.avsc": "{"})
	p := func(n string) string { return filepath.Join(dir, n) }

	code, out, errOut := runCLI("fingerprint", p("a.avsc"), p("b.avsc"))
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != "147736bd7384329a  c3019a328473bd367714  "+p("a.avsc") {
		t.Errorf("stdout:\n%s", out)
	}
	if code, out, _ := runCLI("fingerprint", p("junk.avsc")); code != 1 || !strings.HasPrefix(out, "L3  ") {
		t.Errorf("unparsable: code=%d out=%q", code, out)
	}
	for _, args := range [][]string{{"fingerprint"}, {"fingerprint", p("missing.avsc")}} {
		if code, _, errOut := runCLI(args...); code != 2 || errOut == "" {
			t.Errorf("%v: code=%d err=%q", args, code, errOut)
		}
	}
}
