package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The schema-repo kit lives in examples/schema-repo. These tests keep it
// working: its sample schemas pass `check`, and its immutability script
// enforces the rules in DESIGN.md Sections 5 and 14.

const kitDir = "../../examples/schema-repo"

func TestSampleSchemasPassCheck(t *testing.T) {
	code, out, errOut := runCLI("check", filepath.Join(kitDir, "schemas"))
	if code != 0 {
		t.Fatalf("sample schemas fail check: code=%d\n%s%s", code, out, errOut)
	}
}

func TestCheckImmutableScript(t *testing.T) {
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	script, err := filepath.Abs(filepath.Join(kitDir, "scripts", "check-immutable.sh"))
	if err != nil {
		t.Fatal(err)
	}

	const d = "schemas/orders/OrderPlaced/"
	base := map[string]string{
		d + "OrderPlaced-1.0.avsc": "v1.0",
		d + "OrderPlaced-1.1.avsc": "v1.1",
		d + "OrderPlaced-2.0.avsc": "v2.0",
		"README.md":                "readme",
	}
	tests := []struct {
		name    string
		change  func(t *testing.T, repo string)
		ok      bool
		problem string
	}{
		{"add a minor", func(t *testing.T, r string) { write(t, r, d+"OrderPlaced-2.1.avsc", "v2.1") }, true, ""},
		{"edit non-schema file", func(t *testing.T, r string) { write(t, r, "README.md", "new") }, true, ""},
		{"modify a released file", func(t *testing.T, r string) { write(t, r, d+"OrderPlaced-1.1.avsc", "edited") }, false, "released file modified"},
		{"delete one minor", func(t *testing.T, r string) { remove(t, r, d+"OrderPlaced-1.1.avsc") }, false, "retire a whole major"},
		{"rename a file", func(t *testing.T, r string) {
			gitRun(t, r, "mv", d+"OrderPlaced-1.1.avsc", d+"OrderPlaced-1.2.avsc")
		}, false, "retire a whole major"},
		{"retire a whole major with marker", func(t *testing.T, r string) {
			remove(t, r, d+"OrderPlaced-1.0.avsc")
			remove(t, r, d+"OrderPlaced-1.1.avsc")
			write(t, r, d+"OrderPlaced-1.retired", "")
		}, true, ""},
		{"delete a whole major without marker", func(t *testing.T, r string) {
			remove(t, r, d+"OrderPlaced-1.0.avsc")
			remove(t, r, d+"OrderPlaced-1.1.avsc")
		}, false, "retire a whole major"},
		{"partial retirement with marker", func(t *testing.T, r string) {
			remove(t, r, d+"OrderPlaced-1.0.avsc")
			write(t, r, d+"OrderPlaced-1.retired", "")
		}, false, "partial retirement"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newRepo(t, base)
			tt.change(t, repo)
			gitRun(t, repo, "add", "-A")
			gitRun(t, repo, "commit", "-q", "-m", "change")
			out, code := runScript(t, repo, script, "base")
			if tt.ok && code != 0 {
				t.Fatalf("want pass, got code %d:\n%s", code, out)
			}
			if !tt.ok && (code != 1 || !strings.Contains(out, tt.problem)) {
				t.Fatalf("want failure mentioning %q, got code %d:\n%s", tt.problem, code, out)
			}
		})
	}

	t.Run("deleting a marker", func(t *testing.T) {
		withMarker := map[string]string{d + "OrderPlaced-1.retired": "", d + "OrderPlaced-2.0.avsc": "v2.0"}
		repo := newRepo(t, withMarker)
		remove(t, repo, d+"OrderPlaced-1.retired")
		gitRun(t, repo, "commit", "-q", "-am", "change")
		out, code := runScript(t, repo, script, "base")
		if code != 1 || !strings.Contains(out, "retired marker deleted") {
			t.Fatalf("code %d:\n%s", code, out)
		}
	})
	t.Run("usage", func(t *testing.T) {
		repo := newRepo(t, base)
		if _, code := runScript(t, repo, script); code != 2 {
			t.Fatalf("no args: code %d", code)
		}
	})
}

// newRepo creates a git repo with files committed and tagged "base".
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	gitRun(t, repo, "config", "user.email", "test@example.com")
	gitRun(t, repo, "config", "user.name", "test")
	gitRun(t, repo, "config", "commit.gpgsign", "false")
	for p, body := range files {
		write(t, repo, p, body)
	}
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-q", "-m", "base")
	gitRun(t, repo, "tag", "base")
	return repo
}

func write(t *testing.T, repo, p, body string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, repo, p string) {
	t.Helper()
	gitRun(t, repo, "rm", "-q", p)
}

func gitRun(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func runScript(t *testing.T, repo, script string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		t.Fatalf("run script: %v", err)
	}
	return string(out), 0
}
