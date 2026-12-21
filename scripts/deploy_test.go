package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeployBuildsImageBeforeDeploying(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"scripts", "bin"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"common.sh", "deploy.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "config.yaml"), []byte("domains: [data-cloud.jp]\ntags: [技術, AI]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "go"), []byte("#!/usr/bin/env bash\nif [[ \"$3\" == --validate ]]; then exit 0; fi\nprintf '{\"bindings\":[{\"role\":\"roles/iap.httpsResourceAccessor\",\"members\":[\"domain:data-cloud.jp\"]}]}' > \"$5\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "calls")
	fake := `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GCLOUD_LOG"
if [[ "$1 $2" == 'projects describe' ]]; then echo 123456789; fi
if [[ "$1 $2 $3" == 'artifacts repositories describe' && "${MISSING_REPO:-}" == 1 ]]; then exit 1; fi
`
	curl := "#!/usr/bin/env bash\nprintf 'curl %s\\n' \"$*\" >> \"$GCLOUD_LOG\"\ncat >/dev/null <&0 2>/dev/null || true\nprintf '{\"bindings\":[]}'\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "gcloud"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "deploy.sh"))
	cmd.Env = append(cleanEnv(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "GCLOUD_LOG="+log,
		"PROJECT_ID=test-project", "SERVICE=shiori", "GOOGLE_CLIENT_ID=test-client")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("deploy failed: %v\n%s", err, output)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(data)
	workerDeploy := strings.Index(calls, "run deploy shiori-worker ")
	uiDeploy := strings.Index(calls, "run deploy shiori ")
	if workerDeploy < 0 || uiDeploy < workerDeploy {
		t.Fatalf("worker must be ready before the dispatcher: %s", calls)
	}
	workerCommand := strings.Split(calls[workerDeploy:], "\n")[0]
	if !strings.Contains(workerCommand, "--execution-environment=gen2") {
		t.Fatalf("sandboxed Chromium requires an explicit gen2 worker: %s", workerCommand)
	}
	if !strings.Contains(workerCommand, "--no-allow-unauthenticated --no-iap") || !strings.Contains(workerCommand, "WORKER_ONLY=true") || !strings.Contains(workerCommand, "--timeout=660") || !strings.Contains(workerCommand, "--concurrency=1") {
		t.Fatalf("worker isolation or long request budget missing: %s", workerCommand)
	}
	if !strings.Contains(calls, "tasks queues update shiori-summary") || !strings.Contains(calls, "--member=serviceAccount:shiori-tasks@test-project.iam.gserviceaccount.com --role=roles/run.invoker") || !strings.Contains(calls, "TASKS_QUEUE=projects/test-project/locations/asia-northeast1/queues/shiori-summary") {
		t.Fatalf("task queue or authenticated invocation missing: %s", calls)
	}
	build := strings.Index(calls, "builds submit")
	deploy := strings.Index(calls, "run deploy")
	if build < 0 || deploy < build {
		t.Fatalf("expected Cloud Build before Cloud Run: %s", calls)
	}
	if !strings.Contains(calls[deploy:], "--image=") || strings.Contains(calls[deploy:], "--source=") {
		t.Fatalf("expected Cloud Run to deploy the built image: %s", calls)
	}

	apiDeploy := strings.Index(calls, "run deploy shiori-api ")
	exclusion := strings.Index(calls, "logging sinks update _Default")
	if apiDeploy < 0 || exclusion < 0 || exclusion > apiDeploy || !strings.Contains(calls[apiDeploy:], "API_ONLY=true") || !strings.Contains(calls[apiDeploy:], "--allow-unauthenticated --no-iap") {
		t.Fatalf("API service must be isolated and log exclusion configured first: %s", calls)
	}
	if !strings.Contains(calls[deploy:], "API_BASE_URL=https://shiori-api-") {
		t.Fatalf("missing API endpoint: %s", calls)
	}
	if !strings.Contains(calls[deploy:], "--no-allow-unauthenticated --iap") || !strings.Contains(calls, ":setIamPolicy") || !strings.Contains(calls, "requestedPolicyVersion") {
		t.Fatalf("deploy must enable and configure IAP: %s", calls)
	}
}

func TestDeployCreatesMissingImageRepositoryBeforeBuild(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"scripts", "bin"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"common.sh", "deploy.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "config.yaml"), []byte("domains: [data-cloud.jp]\ntags: [技術, AI]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "go"), []byte("#!/usr/bin/env bash\nif [[ \"$3\" == --validate ]]; then exit 0; fi\nprintf '{\"bindings\":[{\"role\":\"roles/iap.httpsResourceAccessor\",\"members\":[\"domain:data-cloud.jp\"]}]}' > \"$5\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "calls")
	fake := `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GCLOUD_LOG"
if [[ "$1 $2" == 'projects describe' ]]; then echo 123456789; fi
if [[ "$1 $2 $3" == 'artifacts repositories describe' ]]; then exit 1; fi
`
	curl := "#!/usr/bin/env bash\nprintf 'curl %s\\n' \"$*\" >> \"$GCLOUD_LOG\"\ncat >/dev/null <&0 2>/dev/null || true\nprintf '{\"bindings\":[]}'\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "gcloud"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "deploy.sh"))
	cmd.Env = append(cleanEnv(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "GCLOUD_LOG="+log,
		"PROJECT_ID=test-project", "SERVICE=shiori", "GOOGLE_CLIENT_ID=test-client")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("deploy failed: %v\n%s", err, output)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(data)
	create := strings.Index(calls, "artifacts repositories create shiori-images")
	build := strings.Index(calls, "builds submit")
	if create < 0 || build < create {
		t.Fatalf("expected repository creation before build: %s", calls)
	}
}

func TestDeployPassesModelNameAndRegion(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"scripts", "bin"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"common.sh", "deploy.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "config.yaml"), []byte("domains: [data-cloud.jp]\ntags: [技術, AI]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "go"), []byte("#!/usr/bin/env bash\nif [[ \"$3\" == --validate ]]; then exit 0; fi\nprintf '{\"bindings\":[{\"role\":\"roles/iap.httpsResourceAccessor\",\"members\":[\"domain:data-cloud.jp\"]}]}' > \"$5\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "calls")
	fake := `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GCLOUD_LOG"
if [[ "$1 $2" == 'projects describe' ]]; then echo 123456789; fi
`
	curl := "#!/usr/bin/env bash\nprintf 'curl %s\\n' \"$*\" >> \"$GCLOUD_LOG\"\ncat >/dev/null <&0 2>/dev/null || true\nprintf '{\"bindings\":[]}'\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "gcloud"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("passes MODEL_NAME and MODEL_REGION to worker and UI services", func(t *testing.T) {
		_ = os.Remove(log)
		cmd := exec.Command("bash", filepath.Join(root, "scripts", "deploy.sh"))
		cmd.Env = append(cleanEnv(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "GCLOUD_LOG="+log,
			"PROJECT_ID=test-project", "SERVICE=shiori", "GOOGLE_CLIENT_ID=test-client",
			"MODEL_NAME=gemini-2.5-flash", "MODEL_REGION=us-central1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("deploy failed: %v\n%s", err, output)
		}
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		calls := string(data)
		for _, svc := range []string{"run deploy shiori-worker ", "run deploy shiori "} {
			idx := strings.Index(calls, svc)
			if idx < 0 {
				t.Fatalf("missing deploy for %s: %s", svc, calls)
			}
			line := strings.Split(calls[idx:], "\n")[0]
			if !strings.Contains(line, "MODEL_NAME=gemini-2.5-flash,MODEL_REGION=us-central1") {
				t.Fatalf("%s missing MODEL_NAME/MODEL_REGION: %s", svc, line)
			}
		}
	})

	t.Run("rejects unpaired MODEL_NAME without MODEL_REGION", func(t *testing.T) {
		cmd := exec.Command("bash", filepath.Join(root, "scripts", "deploy.sh"))
		cmd.Env = append(cleanEnv(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "GCLOUD_LOG="+log,
			"PROJECT_ID=test-project", "SERVICE=shiori", "GOOGLE_CLIENT_ID=test-client",
			"MODEL_NAME=gemini-2.5-flash", "MODEL_REGION=")
		if output, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected failure when MODEL_REGION is missing, got success:\n%s", output)
		}
	})
}

func TestDeployPassesGeminiEffort(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"scripts", "bin"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"common.sh", "deploy.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "config.yaml"), []byte("domains: [data-cloud.jp]\ntags: [技術, AI]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "go"), []byte("#!/usr/bin/env bash\nif [[ \"$3\" == --validate ]]; then exit 0; fi\nprintf '{\"bindings\":[{\"role\":\"roles/iap.httpsResourceAccessor\",\"members\":[\"domain:data-cloud.jp\"]}]}' > \"$5\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "calls")
	fake := `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GCLOUD_LOG"
if [[ "$1 $2" == 'projects describe' ]]; then echo 123456789; fi
`
	curl := "#!/usr/bin/env bash\nprintf 'curl %s\\n' \"$*\" >> \"$GCLOUD_LOG\"\ncat >/dev/null <&0 2>/dev/null || true\nprintf '{\"bindings\":[]}'\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "gcloud"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		env  []string
		want string
	}{
		{name: "defaults to medium", want: "GEMINI_EFFORT=medium"},
		{name: "passes custom override", env: []string{"GEMINI_EFFORT=high"}, want: "GEMINI_EFFORT=high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(log)
			cmd := exec.Command("bash", filepath.Join(root, "scripts", "deploy.sh"))
			cmd.Env = append(cleanEnv(), append([]string{
				"PATH=" + filepath.Join(root, "bin") + ":" + os.Getenv("PATH"),
				"GCLOUD_LOG=" + log,
				"PROJECT_ID=test-project",
				"SERVICE=shiori",
				"GOOGLE_CLIENT_ID=test-client",
			}, tc.env...)...)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("deploy failed: %v\n%s", err, output)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			calls := string(data)
			for _, svc := range []string{"run deploy shiori-worker ", "run deploy shiori "} {
				idx := strings.Index(calls, svc)
				if idx < 0 {
					t.Fatalf("missing deploy for %s: %s", svc, calls)
				}
				line := strings.Split(calls[idx:], "\n")[0]
				if !strings.Contains(line, tc.want) {
					t.Fatalf("%s missing %q: %s", svc, tc.want, line)
				}
			}
		})
	}
}
