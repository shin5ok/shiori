package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinkAccountsScript(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		t.Helper()
		root := t.TempDir()
		for _, dir := range []string{"scripts", "bin"} {
			if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"common.sh", "link-accounts.sh"} {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if err := os.WriteFile(filepath.Join(root, "scripts", name), data, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		logPath := filepath.Join(root, "go.log")
		fakeGo := `#!/usr/bin/env bash
printf 'EMULATOR=%s ARGS=%s\n' "${FIRESTORE_EMULATOR_HOST:-}" "$*" >> "$GO_LOG"
`
		if err := os.WriteFile(filepath.Join(root, "bin", "go"), []byte(fakeGo), 0o755); err != nil {
			t.Fatal(err)
		}
		return root, logPath
	}

	t.Run("unsets FIRESTORE_EMULATOR_HOST and forwards args to cmd/link-accounts", func(t *testing.T) {
		root, logPath := setup(t)
		cmd := exec.Command("bash", filepath.Join(root, "scripts", "link-accounts.sh"),
			"link", "--base", "a@example.com", "--alias", "b@example.jp", "--dry-run")
		cmd.Env = append(cleanEnv(),
			"PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
			"GO_LOG="+logPath,
			"PROJECT_ID=test-project",
			"SERVICE=shiori",
			"FIRESTORE_EMULATOR_HOST=127.0.0.1:8085",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		want := "EMULATOR= ARGS=run ./cmd/link-accounts --project=test-project link --base a@example.com --alias b@example.jp --dry-run"
		if !strings.Contains(got, want) {
			t.Fatalf("got=%q, want containing %q", got, want)
		}
	})

	t.Run("prints usage and exits non-zero when args missing", func(t *testing.T) {
		root, logPath := setup(t)
		cmd := exec.Command("bash", filepath.Join(root, "scripts", "link-accounts.sh"))
		cmd.Env = append(cleanEnv(),
			"PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
			"GO_LOG="+logPath,
			"PROJECT_ID=test-project",
			"SERVICE=shiori",
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected non-zero exit, got output=%s", out)
		}
		if !strings.Contains(string(out), "Usage:") {
			t.Fatalf("expected usage message, got output=%s", out)
		}
	})
}
