package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTrustWorkspaceRoundTrip(t *testing.T) {
	t.Setenv("USER", "agents-test-user")
	dir := t.TempDir()
	e := env{
		cwd:       filepath.Join(dir, "repo"),
		home:      dir,
		trustPath: filepath.Join(dir, ".agents", "trust.json"),
	}

	trusted, err := isTrusted(e)
	if err != nil {
		t.Fatal(err)
	}
	if trusted {
		t.Fatal("new workspace should not start trusted")
	}

	if _, err := trustWorkspace(e); err != nil {
		t.Fatal(err)
	}

	trusted, err = isTrusted(e)
	if err != nil {
		t.Fatal(err)
	}
	if !trusted {
		t.Fatal("workspace should be trusted after trustWorkspace")
	}

	store, err := readTrustStore(e.trustPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Workspaces) != 1 {
		t.Fatalf("expected one trusted workspace, got %+v", store.Workspaces)
	}
	got := store.Workspaces[0]
	if got.User != "agents-test-user" {
		t.Fatalf("expected trust user to be recorded, got %+v", got)
	}
	if got.Host == "" {
		t.Fatalf("expected trust host to be recorded, got %+v", got)
	}
}

func TestTrustWorkspaceRecordsAndChecksGitRemote(t *testing.T) {
	t.Setenv("USER", "agents-test-user")
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGitConfig(t, repo, "git@example.com:agents/agents.git")
	e := env{
		cwd:       repo,
		home:      dir,
		trustPath: filepath.Join(dir, ".agents", "trust.json"),
	}
	if _, err := trustWorkspace(e); err != nil {
		t.Fatal(err)
	}
	store, err := readTrustStore(e.trustPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Workspaces[0].GitRemote; got != "git@example.com:agents/agents.git" {
		t.Fatalf("expected git remote to be recorded, got %q", got)
	}
	trusted, err := isTrusted(e)
	if err != nil {
		t.Fatal(err)
	}
	if !trusted {
		t.Fatal("workspace should be trusted while remote matches")
	}

	writeGitConfig(t, repo, "git@example.com:someone-else/agents.git")
	trusted, err = isTrusted(e)
	if err != nil {
		t.Fatal(err)
	}
	if trusted {
		t.Fatal("workspace should not stay trusted after origin remote changes")
	}

	record, err := trustWorkspace(e)
	if err != nil {
		t.Fatal(err)
	}
	if record.GitRemote != "git@example.com:someone-else/agents.git" {
		t.Fatalf("expected trust refresh to record changed remote, got %+v", record)
	}
	trusted, err = isTrusted(e)
	if err != nil {
		t.Fatal(err)
	}
	if !trusted {
		t.Fatal("workspace should be trusted again after explicit trust refresh")
	}
}

func TestLegacyTrustRecordWithoutGitRemoteStillMatches(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGitConfig(t, repo, "git@example.com:agents/agents.git")
	e := env{
		cwd:       repo,
		home:      dir,
		trustPath: filepath.Join(dir, ".agents", "trust.json"),
	}
	if err := writeTrustStore(e.trustPath, trustStore{Workspaces: []trustedWorkspace{{
		Path:      repo,
		TrustedAt: time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
	}}}); err != nil {
		t.Fatal(err)
	}
	trusted, err := isTrusted(e)
	if err != nil {
		t.Fatal(err)
	}
	if !trusted {
		t.Fatal("legacy trust record without git remote should remain trusted")
	}
}

func TestRunTrustCommandWritesTrustRecord(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		code := Run([]string{"trust"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		e, err := currentEnv(bytes.NewBuffer(nil))
		if err != nil {
			t.Fatal(err)
		}
		trusted, err := isTrusted(e)
		if err != nil {
			t.Fatal(err)
		}
		if !trusted {
			t.Fatal("workspace should be trusted after agents trust")
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run trust code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "trusted:") {
		t.Fatalf("expected trust output, got:\n%s", out.String())
	}
}

func TestRunTrustCommandJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		if err := os.MkdirAll(filepath.Join(cwd, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeGitConfig(t, cwd, "git@example.com:agents/agents.git")
		code := Run([]string{"trust", "--json"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		e, err := currentEnv(bytes.NewBuffer(nil))
		if err != nil {
			t.Fatal(err)
		}
		trusted, err := isTrusted(e)
		if err != nil {
			t.Fatal(err)
		}
		if !trusted {
			t.Fatal("workspace should be trusted after agents trust --json")
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run trust --json code=%d stderr=%s", code, errOut.String())
	}
	var got trustJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("trust JSON should decode: %v\n%s", err, out.String())
	}
	if got.Trust != "trusted" || got.Workspace == "" || got.GitRemote != "git@example.com:agents/agents.git" {
		t.Fatalf("unexpected trust JSON: %+v", got)
	}
}

func TestRunTrustCommandRejectsUnknownFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"trust", "--later"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatal("expected trust with unknown flag to fail")
	}
	if !strings.Contains(errOut.String(), "unknown flag --later") {
		t.Fatalf("expected unknown flag error, got %q", errOut.String())
	}
}

func TestRunStatusDoesNotPrintBanner(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run status code=%d stderr=%s", code, errOut.String())
	}
	if strings.Contains(out.String(), "AGENTS") {
		t.Fatalf("status should not print interactive banner, got:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "active task: none") {
		t.Fatalf("status should show active task, got:\n%s", out.String())
	}
}

func TestRunStatusShowsHumanApprovalBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Human Boundary"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		verificationDir := filepath.Join(cwd, stateDir, task.Path, "verification")
		if err := os.MkdirAll(verificationDir, 0o755); err != nil {
			t.Fatal(err)
		}
		verification := "# Verification: checks\n\nResult: pass\nBy: reviewer\n\nchecks passed\n"
		if err := os.WriteFile(filepath.Join(verificationDir, "2026-06-05T100100Z-checks.md"), []byte(verification), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run status code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"active task: Human Boundary",
		"next role: human",
		"next action: approve archive, commit, or next task",
		"boundary: human approval required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("status missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "AGENTS") {
		t.Fatalf("status should stay banner-free, got:\n%s", got)
	}
}

func TestRunUnknownCommandUsesPublicCLIError(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"review", "this", "repo"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatal("expected unknown command to fail")
	}
	got := errOut.String()
	if !strings.Contains(got, "unknown command: review this repo") {
		t.Fatalf("expected unknown command error, got %q", got)
	}
	if strings.Contains(got, "wiring gap") || strings.Contains(got, "internal error") {
		t.Fatalf("unknown command should not expose implementation-detail wording, got %q", got)
	}
	if !strings.Contains(got, "agents help") {
		t.Fatalf("expected help hint, got %q", got)
	}
}

func TestRunVersionCommand(t *testing.T) {
	old := versionInfo
	t.Cleanup(func() { versionInfo = old })
	SetVersion("v1.2.3", "abc123", "2026-06-05")
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"version"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run version code=%d stderr=%s", code, errOut.String())
	}
	if got := out.String(); !strings.Contains(got, "agents v1.2.3 (abc123, 2026-06-05)") {
		t.Fatalf("unexpected version output: %q", got)
	}
}

func TestHelpShowsTrustCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"help"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run help code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "agents trust [--json]") {
		t.Fatalf("help should show trust command, got:\n%s", out.String())
	}
}

func TestStatusShowsActiveTaskSummary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		taskDir := filepath.Join(cwd, ".agents", "tasks", "2026-06-04-001-demo--demo-1")
		if err := os.MkdirAll(taskDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "active"), []byte("tasks/2026-06-04-001-demo--demo-1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		task := "# Demo Task\n\nstatus: active\n\nA demo task.\n"
		if err := os.WriteFile(filepath.Join(taskDir, "task.md"), []byte(task), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run status code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"active task: Demo Task",
		"task status: active",
		"task path: tasks/2026-06-04-001-demo--demo-1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("status missing %q, got:\n%s", want, got)
		}
	}
}

func TestStatusShowsActiveTaskRecordSummary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Record Summary"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addDecision(e, []string{"Record summary should count decisions"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Please review status output"}, time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		openFinding, err := addFinding(e, []string{"open issue"}, time.Date(2026, 6, 5, 10, 3, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		fixedFinding, err := addFinding(e, []string{"fixed issue"}, time.Date(2026, 6, 5, 10, 4, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := updateFindingStatus(e, []string{fixedFinding.Path}, "fixed", "Fixed", time.Date(2026, 6, 5, 10, 5, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		verifiedFinding, err := addFinding(e, []string{"verified issue"}, time.Date(2026, 6, 5, 10, 6, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := updateFindingStatus(e, []string{verifiedFinding.Path, "--by", "implementer"}, "fixed", "Fixed", time.Date(2026, 6, 5, 10, 6, 30, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := updateFindingStatus(e, []string{verifiedFinding.Path, "--by", "reviewer"}, "verified", "Verification", time.Date(2026, 6, 5, 10, 7, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, ".agents", task.Path, "verification"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", task.Path, "verification", "2026-06-05T100800Z-go-test.md"), []byte("# Verification\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if openFinding.Path == "" {
			t.Fatal("open finding should exist")
		}
		return Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run status code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"next: decide next step",
		"findings: open=1 fixed=1 verified=1",
		"records: decisions=1 handoffs=1 verification=1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("status missing %q, got:\n%s", want, got)
		}
	}
}

func TestStatusJSONNoActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"status", "--json"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run status --json code=%d stderr=%s", code, errOut.String())
	}
	var got struct {
		Workspace  string          `json:"workspace"`
		Trust      string          `json:"trust"`
		ActiveTask json.RawMessage `json:"active_task"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("status JSON should decode: %v\n%s", err, out.String())
	}
	if got.Workspace == "" || got.Trust != "not trusted" {
		t.Fatalf("unexpected status JSON: %+v", got)
	}
	if string(got.ActiveTask) != "null" {
		t.Fatalf("expected active_task null, got %s", got.ActiveTask)
	}
}

func TestStatusJSONActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"JSON Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addDecision(e, []string{"Expose status as JSON"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, ".agents", task.Path, "verification"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", task.Path, "verification", "2026-06-05T100200Z-json.md"), []byte("# Verification\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"status", "--json"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run status --json code=%d stderr=%s", code, errOut.String())
	}
	var got statusJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("status JSON should decode: %v\n%s", err, out.String())
	}
	if got.ActiveTask == nil {
		t.Fatal("expected active task")
	}
	if got.ActiveTask.Title != "JSON Task" || got.ActiveTask.Records.Decisions != 1 || got.ActiveTask.Records.Verification != 1 {
		t.Fatalf("unexpected active task JSON: %+v", got.ActiveTask)
	}
}

func TestStatusJSONRejectsUnknownFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"status", "--nope"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatal("expected status with unknown flag to fail")
	}
	if !strings.Contains(errOut.String(), "unknown flag --nope") {
		t.Fatalf("expected unknown flag error, got %q", errOut.String())
	}
}

func TestActiveTaskRejectsEscapingPath(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents", "active"), []byte("../outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readActiveTask(repo); got.Path != "" {
		t.Fatalf("expected escaping active path to be ignored, got %+v", got)
	}
}

func TestInitCreatesShareableWorkspaceState(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		code := Run([]string{"init"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		got := out.String()
		for _, want := range []string{
			"task state: share",
			"created: .agents/config.yml",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("init output missing %q, got:\n%s", want, got)
			}
		}
		config, err := os.ReadFile(filepath.Join(cwd, ".agents", "config.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(config), "commit_chunks: true") {
			t.Fatalf("expected shared config, got:\n%s", config)
		}
		for _, want := range []string{
			"implementer: agent",
			"reviewer: codex",
			"coordinator: codex",
			`codex_model: ""`,
			`codex_reasoning: ""`,
			`claude_model: ""`,
			`claude_effort: ""`,
			`cursor_model: ""`,
		} {
			if !strings.Contains(string(config), want) {
				t.Fatalf("expected default role %q, got:\n%s", want, config)
			}
		}
		if _, err := os.Stat(filepath.Join(cwd, ".agents", "tasks")); err != nil {
			t.Fatal(err)
		}
		agentsIgnore, err := os.ReadFile(filepath.Join(cwd, ".agents", ".gitignore"))
		if err != nil {
			t.Fatal(err)
		}
		if string(agentsIgnore) != "runs/\ntmp/\nactive\n" {
			t.Fatalf("expected .agents/.gitignore to ignore runs, tmp, and active, got:\n%s", agentsIgnore)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run init code=%d stderr=%s", code, errOut.String())
	}
}

func TestInitKeepsExistingAgentsGitignore(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", ".gitignore"), []byte("cache/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"init"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		got, err := os.ReadFile(filepath.Join(cwd, ".agents", ".gitignore"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "cache/\nruns/\ntmp/\nactive\n" {
			t.Fatalf("unexpected .agents/.gitignore:\n%s", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run init code=%d stderr=%s", code, errOut.String())
	}
}

func TestInitLocalAddsAgentsToGitignore(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		if err := os.WriteFile(filepath.Join(cwd, ".gitignore"), []byte("bin/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"init", "--local"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		config, err := os.ReadFile(filepath.Join(cwd, ".agents", "config.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(config), "commit_chunks: false") {
			t.Fatalf("expected local config, got:\n%s", config)
		}
		ignore, err := os.ReadFile(filepath.Join(cwd, ".gitignore"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(ignore), ".agents/") {
			t.Fatalf("expected .agents/ in .gitignore, got:\n%s", ignore)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run init --local code=%d stderr=%s", code, errOut.String())
	}
}

func TestInitKeepsExistingConfig(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte("custom: true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"init"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		if !strings.Contains(out.String(), "kept: .agents/config.yml") {
			t.Fatalf("expected kept config output, got:\n%s", out.String())
		}
		config, err := os.ReadFile(filepath.Join(cwd, ".agents", "config.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if string(config) != "custom: true\n" {
			t.Fatalf("config should not be overwritten, got:\n%s", config)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run init code=%d stderr=%s", code, errOut.String())
	}
}

func TestInitRejectsUnknownFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"init", "--maybe"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected init with unknown flag to fail")
	}
	if !strings.Contains(errOut.String(), "unknown flag") {
		t.Fatalf("expected unknown flag error, got %q", errOut.String())
	}
}

func TestCompletionZshPrintsScript(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"completion", "zsh"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run completion zsh code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"#compdef agents",
		"'init:initialize Agents state'",
		"'completion:generate shell completion'",
		"'--local:ignore .agents in this repo'",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("completion script missing %q, got:\n%s", want, got)
		}
	}
}

func TestCompletionInstallZshWritesCompletionAndZshrc(t *testing.T) {
	var out, errOut bytes.Buffer
	var testHome string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		testHome = home
		return Run([]string{"completion", "install-zsh"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run completion install-zsh code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "installed:") {
		t.Fatalf("install output should mention installed path, got:\n%s", out.String())
	}
	completion, err := os.ReadFile(filepath.Join(testHome, ".zsh", "completions", "_agents"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(completion), "#compdef agents") {
		t.Fatalf("completion file missing script:\n%s", completion)
	}
	zshrc, err := os.ReadFile(filepath.Join(testHome, ".zshrc"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".zsh/completions", "autoload -Uz compinit", "compinit"} {
		if !strings.Contains(string(zshrc), want) {
			t.Fatalf(".zshrc missing %q:\n%s", want, zshrc)
		}
	}
}

func TestStartOpensTaskAndHandoffToImplementer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		code := Run([]string{"start", "Fix todo search", "--ref", "BUG-44", "Fix uppercase todo matching and add tests"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		active := readActiveTask(cwd)
		if active.Title != "Fix todo search" {
			t.Fatalf("unexpected active task: %+v", active)
		}
		handoffDir := filepath.Join(cwd, ".agents", active.Path, "handoffs")
		entries, err := os.ReadDir(handoffDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one handoff, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(handoffDir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{"To: implementer", "Fix uppercase todo matching and add tests"} {
			if !strings.Contains(got, want) {
				t.Fatalf("handoff missing %q, got:\n%s", want, got)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run start code=%d stderr=%s", code, errOut.String())
	}
	for _, want := range []string{"started task: Fix todo search", "handoff to: implementer"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("start output missing %q, got:\n%s", want, out.String())
		}
	}
}

func TestAgentInboxAddressingFilteringAndConsume(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json"), actor: "supervisor"}
		if _, err := openTask(e, []string{"Agent Inbox"}, time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := addRegisteredAgent(e, []string{"alice", "--role", "implementer", "--harness", "cursor"}); err != nil {
			t.Fatal(err)
		}
		if err := addRegisteredAgent(e, []string{"bob", "--role", "reviewer", "--harness", "codex"}); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "role work"}, time.Date(2026, 7, 21, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		direct, err := addHandoff(e, []string{"--to", "implementer", "--agent", "alice", "direct work"}, time.Date(2026, 7, 21, 10, 2, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "review work"}, time.Date(2026, 7, 21, 10, 3, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		alice, err := listInboxItems(e, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if len(alice) != 2 {
			t.Fatalf("alice should see role and direct handoffs, got %+v", alice)
		}
		bob, err := listInboxItems(e, "bob")
		if err != nil {
			t.Fatal(err)
		}
		if len(bob) != 1 || bob[0].Text != "review work" {
			t.Fatalf("bob should only see reviewer role handoff, got %+v", bob)
		}
		id := strings.TrimSuffix(filepath.Base(direct.Path), ".md")
		if _, err := consumeInboxItem(e, "alice", id); err != nil {
			t.Fatal(err)
		}
		if _, err := consumeInboxItem(e, "alice", id); err != nil {
			t.Fatalf("consume should be idempotent: %v", err)
		}
		alice, err = listInboxItems(e, "alice")
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range alice {
			if item.ID == id && !item.Consumed {
				t.Fatalf("expected %s consumed in %+v", id, alice)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestAgentRegistrationRejectsUnsafeNames(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Agent Names"}, time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"../reviewer", "reviewer/one", "reviewer one", ".."} {
			if err := addRegisteredAgent(e, []string{name, "--role", "reviewer"}); err == nil {
				t.Fatalf("expected unsafe agent name %q to fail", name)
			}
		}
		if err := addRegisteredAgent(e, []string{"reviewer.one-2", "--role", "reviewer", "--harness", "codex"}); err != nil {
			t.Fatalf("expected safe agent name to register: %v", err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestAddressedHandoffRequiresRegisteredAgent(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Registered Targets"}, time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "--agent", "missing", "direct work"}, time.Date(2026, 7, 21, 10, 1, 0, 0, time.UTC)); err == nil {
			t.Fatal("expected direct handoff to an unregistered agent to fail")
		}
		if err := addRegisteredAgent(e, []string{"reviewer-one", "--role", "reviewer"}); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "--agent", "reviewer-one", "direct work"}, time.Date(2026, 7, 21, 10, 2, 0, 0, time.UTC)); err == nil {
			t.Fatal("expected direct handoff to reject role mismatch")
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "--agent", "reviewer-one", "direct work"}, time.Date(2026, 7, 21, 10, 3, 0, 0, time.UTC)); err != nil {
			t.Fatalf("expected direct handoff to registered agent to succeed: %v", err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestParseInboxHandoffOnlyUsesHeaderBlockForRouting(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name      string
		content   string
		wantTo    string
		wantAgent string
		wantFrom  string
	}{
		{
			name: "addressed header with inert body and quoted handoff",
			content: strings.Join([]string{
				"# Handoff: implementer",
				"",
				"To: Implementer",
				"Agent: Alice.One",
				"From: Supervisor",
				"",
				"Body line",
				"To: reviewer",
				"From: body",
				"Agent: bob",
				"",
				"> # Handoff: reviewer",
				">",
				"> To: reviewer",
				"> Agent: bob",
				"> From: quoted",
				"",
			}, "\n"),
			wantTo:    "Implementer",
			wantAgent: "Alice.One",
			wantFrom:  "Supervisor",
		},
		{
			name: "case insensitive role header",
			content: strings.Join([]string{
				"# Handoff: reviewer",
				"",
				"tO: reviewer",
				"fRoM: implementer",
				"",
				"Agent: body-only",
				"",
			}, "\n"),
			wantTo:   "reviewer",
			wantFrom: "implementer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(tt.name, " ", "-")+".md")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			item, err := parseInboxHandoff(path, "tasks/test", filepath.Base(path))
			if err != nil {
				t.Fatal(err)
			}
			if item.To != tt.wantTo || item.Agent != tt.wantAgent || item.From != tt.wantFrom {
				t.Fatalf("routing should come only from header block: %+v", item)
			}
			if strings.Contains(item.Agent, "body-only") {
				t.Fatalf("body agent line should not control routing: %+v", item)
			}
		})
	}
}

func TestInboxWatchEmitsExistingAndNewMatchingItems(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Watch Inbox"}, time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := addRegisteredAgent(e, []string{"alice", "--role", "implementer"}); err != nil {
			t.Fatal(err)
		}
		if err := addRegisteredAgent(e, []string{"bob", "--role", "reviewer"}); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "existing work"}, time.Date(2026, 7, 21, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		consumed, err := addHandoff(e, []string{"--to", "implementer", "--agent", "alice", "consumed work"}, time.Date(2026, 7, 21, 10, 1, 30, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		consumedID := strings.TrimSuffix(filepath.Base(consumed.Path), ".md")
		if _, err := consumeInboxItem(e, "alice", consumedID); err != nil {
			t.Fatal(err)
		}

		ready := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		restoreSleep := setInboxWatchSleep(func() {
			once.Do(func() { close(ready) })
			<-release
		})
		defer func() {
			restoreSleep()
			close(release)
		}()

		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		var errOut bytes.Buffer
		lineCh := make(chan string, 2)
		errCh := make(chan error, 1)
		go func() {
			scanner := bufio.NewScanner(reader)
			for scanner.Scan() {
				lineCh <- scanner.Text()
			}
			if err := scanner.Err(); err != nil {
				errCh <- err
			}
		}()
		go runInboxWatch(writer, &errOut, e, inboxOptions{As: "alice", Watch: true})

		event := readInboxWatchEvent(t, lineCh, errCh, &errOut)
		if event.Event != "inbox_item" || event.Agent != "alice" || event.Item.Text != "existing work" {
			t.Fatalf("unexpected existing watch event: %+v", event)
		}

		<-ready
		if _, err := addHandoff(e, []string{"--to", "reviewer", "wrong role"}, time.Date(2026, 7, 21, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "--agent", "bob", "wrong agent"}, time.Date(2026, 7, 21, 10, 3, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "--agent", "alice", "new direct work"}, time.Date(2026, 7, 21, 10, 4, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		release <- struct{}{}

		event = readInboxWatchEvent(t, lineCh, errCh, &errOut)
		if event.Event != "inbox_item" || event.Agent != "alice" || event.Item.Text != "new direct work" {
			t.Fatalf("unexpected new watch event: %+v", event)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func readInboxWatchEvent(t *testing.T, lineCh <-chan string, errCh <-chan error, errOut *bytes.Buffer) struct {
	Event string    `json:"event"`
	Agent string    `json:"agent"`
	Item  inboxItem `json:"item"`
} {
	t.Helper()
	select {
	case err := <-errCh:
		t.Fatalf("watch read failed: %v stderr=%s", err, errOut.String())
	case line := <-lineCh:
		var event struct {
			Event string    `json:"event"`
			Agent string    `json:"agent"`
			Item  inboxItem `json:"item"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("watch line should be stable JSON: %v\n%s", err, line)
		}
		return event
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for watch event stderr=%s", errOut.String())
	}
	return struct {
		Event string    `json:"event"`
		Agent string    `json:"agent"`
		Item  inboxItem `json:"item"`
	}{}
}

func TestCLIInboxConsumeFlagAloneConsumesReturnedItems(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Consume Inbox"}, time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := addRegisteredAgent(e, []string{"alice", "--role", "implementer"}); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "first"}, time.Date(2026, 7, 21, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "second"}, time.Date(2026, 7, 21, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"inbox", "--as", "alice", "--consume", "--json"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			return code
		}
		var payload struct {
			Consumed int         `json:"consumed"`
			Items    []inboxItem `json:"items"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Consumed != 2 || len(payload.Items) != 2 {
			t.Fatalf("expected two consumed items, got %+v output=%s", payload, out.String())
		}
		out.Reset()
		if code := Run([]string{"inbox", "--as", "alice", "--consume", "--json"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			return code
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Consumed != 0 || len(payload.Items) != 0 {
			t.Fatalf("expected idempotent empty consume, got %+v", payload)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run inbox consume code=%d stderr=%s", code, errOut.String())
	}
}

func TestWatchAsEmitsInboxEvent(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Watch As"}, time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := addRegisteredAgent(e, []string{"alice", "--role", "implementer"}); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		restoreSleep := setInboxWatchSleep(func() {
			once.Do(func() { close(ready) })
			<-release
		})
		defer func() {
			restoreSleep()
			close(release)
		}()

		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		var errOut bytes.Buffer
		go Run([]string{"watch", "--as", "alice"}, bytes.NewBuffer(nil), writer, &errOut)
		<-ready
		if _, err := addHandoff(e, []string{"--to", "implementer", "--agent", "alice", "watch command work"}, time.Date(2026, 7, 21, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		release <- struct{}{}
		lineCh := make(chan string, 1)
		go func() {
			line, _ := bufio.NewReader(reader).ReadString('\n')
			lineCh <- line
		}()
		select {
		case line := <-lineCh:
			if !strings.Contains(line, `"event":"inbox_item"`) || !strings.Contains(line, "watch command work") {
				t.Fatalf("unexpected watch line %q stderr=%s", line, errOut.String())
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for agents watch --as output stderr=%s", errOut.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestStartRequiresInstruction(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"start", "Fix todo search"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatal("expected start without instruction to fail")
	}
	if !strings.Contains(errOut.String(), "instruction text is required") {
		t.Fatalf("expected instruction error, got %q", errOut.String())
	}
}

func TestSplitGoText(t *testing.T) {
	for _, tc := range []struct {
		text, title, instruction string
	}{
		{"Add /history command", "Add /history command", "Add /history command"},
		{"History: support /history in the terminal", "History", "support /history in the terminal"},
		{"Fix http://example.com link", "Fix http://example.com link", "Fix http://example.com link"},
		{"Trailing colon: ", "Trailing colon: ", "Trailing colon: "},
	} {
		title, instruction := splitGoText(tc.text)
		if title != tc.title || instruction != tc.instruction {
			t.Fatalf("splitGoText(%q) = (%q, %q), want (%q, %q)", tc.text, title, instruction, tc.title, tc.instruction)
		}
	}
}

func TestGoRequiresTrustBeforeCreatingTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		code := Run([]string{"go", "Add /history command"}, bytes.NewBuffer(nil), &out, &errOut)
		if _, err := os.Stat(filepath.Join(cwd, ".agents", "tasks")); !os.IsNotExist(err) {
			t.Fatalf("untrusted go must not create task state, stat err=%v", err)
		}
		return code
	})
	if code != 1 {
		t.Fatalf("expected untrusted go to exit 1, got %d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "not trusted") {
		t.Fatalf("expected trust error, got %q", errOut.String())
	}
}

func TestGoRequiresInstruction(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"go"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 2 {
		t.Fatalf("expected usage error exit 2, got %d", code)
	}
	if !strings.Contains(errOut.String(), "instruction text is required") {
		t.Fatalf("expected instruction error, got %q", errOut.String())
	}
}

func TestGoOpensTaskScopeAndHandoffWithoutConfiguredRoles(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"go", "History: support /history in the terminal"}, bytes.NewBuffer(nil), &out, &errOut)
		active := readActiveTask(cwd)
		if active.Title != "History" {
			t.Fatalf("expected title from colon split, got %+v", active)
		}
		scope, err := os.ReadFile(filepath.Join(cwd, ".agents", active.Path, "scope.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(scope), "support /history in the terminal") {
			t.Fatalf("scope missing instruction:\n%s", scope)
		}
		handoffDir := filepath.Join(cwd, ".agents", active.Path, "handoffs")
		entries, err := os.ReadDir(handoffDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one handoff, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(handoffDir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"To: implementer", "support /history in the terminal"} {
			if !strings.Contains(string(data), want) {
				t.Fatalf("handoff missing %q, got:\n%s", want, data)
			}
		}
		return code
	})
	// No roles configured: the loop stops at "unconfigured" with exit 0.
	if code != 0 {
		t.Fatalf("expected go to stop cleanly at unconfigured, code=%d stderr=%s", code, errOut.String())
	}
	for _, want := range []string{"task: History", "agent: not configured for implementer"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("go output missing %q, got:\n%s", want, out.String())
		}
	}
}

func TestGoReportsLoopErrorsAsGo(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		implementer := filepath.Join(cwd, "implementer.sh")
		if err := os.WriteFile(implementer, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + implementer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"go", "Doomed task"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 1 {
		t.Fatalf("expected failing loop to exit 1, got %d", code)
	}
	if !strings.Contains(errOut.String(), "agents: go: implementer command failed") {
		t.Fatalf("expected error attributed to go, got %q", errOut.String())
	}
	if strings.Contains(errOut.String(), "agents: run:") {
		t.Fatalf("go must not report errors as agents: run:, got %q", errOut.String())
	}
}

func TestGoRunsLoopToHumanBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		// go opens the task itself, so the stubs locate it by glob. Stub
		// records use far-future timestamps to sort after go's own handoff.
		implementer := filepath.Join(cwd, "implementer.sh")
		implementerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"trap 'exit 0' INT TERM",
			"task_dir=$(echo .agents/tasks/*)",
			"mkdir -p \"$task_dir/handoffs\"",
			"cat > \"$task_dir/handoffs/2099-01-01T000100Z-handoff-to-reviewer.md\" <<'EOF'",
			"# Handoff: reviewer",
			"",
			"To: reviewer",
			"From: implementer",
			"",
			"Ready for review.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(implementer, []byte(implementerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"task_dir=$(echo .agents/tasks/*)",
			"mkdir -p \"$task_dir/verification\"",
			"cat > \"$task_dir/verification/2099-01-01T000200Z-checks.md\" <<'EOF'",
			"# Verification: checks",
			"",
			"Result: pass",
			"By: reviewer",
			"",
			"All checks pass.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"go", "Add /history command"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("expected go to reach human boundary, code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	got := out.String()
	for _, want := range []string{
		"task: Add /history command",
		"running implementer...",
		"running reviewer...",
		"human approval required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("go output missing %q:\n%s", want, got)
		}
	}
}

func TestInteractiveRejectsUntrustedNonTTY(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run(nil, bytes.NewBufferString(""), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected non-tty untrusted run to fail")
	}
	if !strings.Contains(errOut.String(), "not trusted") {
		t.Fatalf("expected trust error, got %q", errOut.String())
	}
	if strings.Contains(out.String(), "AGENTS") || strings.Contains(out.String(), "o---o") {
		t.Fatalf("non-tty untrusted run should not print banner, got:\n%s", out.String())
	}
}

func TestInteractiveTrustThenRunsLoop(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		writeDemoActiveTask(t, cwd)
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     true,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		return runInteractive(bytes.NewBufferString("y\n/status\n/quit\n"), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"AGENTS",
		"Trusted this folder.",
		"active task: Demo Task",
		"Type plain text to chat with the coordinator.",
		"Press ? for shortcuts",
		"Tab completes slash commands",
		"› ",
		"Goodbye.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive output missing %q, got:\n%s", want, got)
		}
	}
	if strings.Count(got, "active task: Demo Task") < 2 {
		t.Fatalf("status command should print the active task again, got:\n%s", got)
	}
}

func TestPrintBannerUsesFullAgentsWordmark(t *testing.T) {
	var out bytes.Buffer
	printBanner(&out)
	got := out.String()
	for _, want := range []string{
		"AGENTS",
		"   / \\   __ _  ___ _ __ | |_ ___ ",
		" / ___ \\ (_| |  __/ | | | |_\\__ \\",
		"        |___/                     ",
		"coding agents, coordinated",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("banner missing %q, got:\n%s", want, got)
		}
	}
	if lines := strings.Count(strings.TrimRight(got, "\n"), "\n") + 1; lines != 8 {
		t.Fatalf("banner should be 8 lines, got %d:\n%s", lines, got)
	}
}

func TestInteractiveCanDisableBanner(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		writeDemoActiveTask(t, cwd)
		e := env{
			cwd:           cwd,
			home:          home,
			isTTY:         true,
			disableBanner: true,
			trustPath:     filepath.Join(home, ".agents", "trust.json"),
		}
		return runInteractive(bytes.NewBufferString("y\n/status\n/quit\n"), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	if strings.Contains(got, "coding agents, coordinated") || strings.Contains(got, "/ ___ \\") {
		t.Fatalf("disabled banner should not print wordmark, got:\n%s", got)
	}
	for _, want := range []string{
		"Trusted this folder.",
		"active task: Demo Task",
		"Goodbye.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive output missing %q, got:\n%s", want, got)
		}
	}
}

func TestBannerDisabledFromEnv(t *testing.T) {
	for _, value := range []string{"1", "true", "TRUE", "yes", "on"} {
		if !bannerDisabledFromEnv(value) {
			t.Fatalf("expected %q to disable banner", value)
		}
	}
	for _, value := range []string{"", "0", "false", "no", "off", "sometimes"} {
		if bannerDisabledFromEnv(value) {
			t.Fatalf("expected %q not to disable banner", value)
		}
	}
}

func TestInteractiveHelpAndExit(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		return runInteractive(bytes.NewBufferString("?\n/exit\n"), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"Shortcuts:",
		"Plain text  Chat with the coordinator",
		"Tab         Complete a unique slash command",
		"Slash commands:",
		`/status`,
		"Show workspace, active task, and record counts",
		`/task open|use|scope|status|next ...`,
		`/decision add "text"`,
		"/run",
		"/quit",
		"Goodbye.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive help missing %q, got:\n%s", want, got)
		}
	}
}

func TestInteractiveSlashPrefixShowsMatchingCommands(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		return runInteractive(bytes.NewBufferString("/st\n/\n/quit\n"), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "/status") || !strings.Contains(got, "Show workspace, active task, and record counts") {
		t.Fatalf("prefix should suggest /status, got:\n%s", got)
	}
	if !strings.Contains(got, "/start") || !strings.Contains(got, "Fast path") {
		t.Fatalf("bare slash should show full command menu, got:\n%s", got)
	}
	if strings.Contains(got, "unknown command: /st") {
		t.Fatalf("prefix should not run as unknown command, got:\n%s", got)
	}
}

func TestInteractiveUniqueSlashPrefixExecutes(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		return runInteractive(bytes.NewBufferString("/q\n"), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Goodbye.") {
		t.Fatalf("/q should resolve to /quit, got:\n%s", out.String())
	}
}

func TestInteractiveExactQuitExits(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		return runInteractive(bytes.NewBufferString("/quit\n"), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Goodbye.") {
		t.Fatalf("/quit should exit, got:\n%s", out.String())
	}
	if strings.Contains(errOut.String(), "unknown command") {
		t.Fatalf("/quit should not produce unknown command, got stderr:\n%s", errOut.String())
	}
}

func TestInteractiveUniqueSlashPrefixPreservesArgs(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		input := strings.Join([]string{
			`/task open "Prefix Task"`,
			`/dec add "Prefixes resolve"`,
			`/sta`,
			`/qu`,
			"",
		}, "\n")
		return runInteractive(bytes.NewBufferString(input), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"decision: Prefixes resolve",
		"Slash commands:",
		"/start",
		"/status",
		"Goodbye.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive output missing %q, got:\n%s", want, got)
		}
	}
}

func TestCompleteSlashInputCompletesUniquePrefix(t *testing.T) {
	got, ok := completeSlashInput("/qu")
	if !ok || got != "/quit " {
		t.Fatalf("completeSlashInput(/qu) got %q ok=%v", got, ok)
	}
}

func TestCompleteSlashInputLeavesAmbiguousPrefix(t *testing.T) {
	got, ok := completeSlashInput("/st")
	if ok || got != "/st" {
		t.Fatalf("completeSlashInput(/st) got %q ok=%v", got, ok)
	}
}

func TestComposerSuggestionsHideExactCommand(t *testing.T) {
	if got := composerSuggestionLines("/quit", false); len(got) != 0 {
		t.Fatalf("exact slash command should not keep suggestions open, got %#v", got)
	}
	if got := composerSuggestionLines("/qu", false); len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "/quit") {
		t.Fatalf("partial slash command should suggest /quit, got %#v", got)
	}
}

func TestRenderComposerLineColorsExactSlashCommand(t *testing.T) {
	got := renderComposerLine("/implement all", true)
	if !strings.Contains(got, "\x1b[36m/implement\x1b[0m all") {
		t.Fatalf("slash command should be colored, got %q", got)
	}
	if plain := renderComposerLine("/implement all", false); plain != "/implement all" {
		t.Fatalf("plain composer line got %q", plain)
	}
}

func TestComposerSuggestionsAreCompact(t *testing.T) {
	got := composerSuggestionLines("/", false)
	if len(got) > liveSuggestionLimit+1 {
		t.Fatalf("live suggestions should stay compact, got %d lines: %#v", len(got), got)
	}
	text := strings.Join(got, "\n")
	if !strings.Contains(text, "more") || !strings.Contains(text, "? for all") {
		t.Fatalf("compact suggestions should point to full help, got:\n%s", text)
	}
}

func TestReadComposerLineIgnoresArrowKeys(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	go func() {
		_, _ = write.Write([]byte("\x1b[A\x1b[A/review\n"))
	}()
	var out bytes.Buffer
	got, err := readComposerLine(read, &out, env{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/review" {
		t.Fatalf("composer should ignore arrow keys, got %q; rendered:\n%s", got, out.String())
	}
}

func TestReadComposerLineNavigatesHistory(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	history := []string{"/review --max-iterations 6", "/implement all"}
	go func() {
		_, _ = write.Write([]byte("\x1b[A\n"))
	}()
	var out bytes.Buffer
	got, err := readComposerLine(read, &out, env{}, &history)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/implement all" {
		t.Fatalf("composer history got %q", got)
	}
}

func TestAppendCommandHistoryTrimsDedupesAndCaps(t *testing.T) {
	var history []string
	history = appendCommandHistory(history, "  /run  ")
	history = appendCommandHistory(history, "/run")
	history = appendCommandHistory(history, "")
	if len(history) != 1 || history[0] != "/run" {
		t.Fatalf("history should trim, skip blank, and dedupe adjacent entries, got %#v", history)
	}
	for i := 0; i < 120; i++ {
		history = appendCommandHistory(history, fmt.Sprintf("/cmd-%03d", i))
	}
	if len(history) != 100 {
		t.Fatalf("history should be capped at 100 entries, got %d", len(history))
	}
	if history[0] != "/cmd-020" || history[len(history)-1] != "/cmd-119" {
		t.Fatalf("history cap kept wrong entries: first=%q last=%q", history[0], history[len(history)-1])
	}
}

func TestReadEscapeInputHandlesApplicationCursorKeys(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	go func() {
		_, _ = write.Write([]byte("OA"))
	}()
	escape, pasted, ok, err := readEscapeInput(read)
	if err != nil {
		t.Fatal(err)
	}
	if escape != "up" || pasted != "" || ok {
		t.Fatalf("application cursor key got escape=%q pasted=%q ok=%v", escape, pasted, ok)
	}
}

func TestReadBracketedPasteBodyReturnsPastedText(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	go func() {
		_, _ = write.Write([]byte("hello\nworld\x1b[201~"))
	}()
	got, ok, err := readBracketedPasteBody(read)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || got != "hello\nworld" {
		t.Fatalf("bracketed paste got %q ok=%v", got, ok)
	}
}

func TestParseInteractiveRoleCommandArgsAcceptsText(t *testing.T) {
	maxRuns, note, err := parseInteractiveRoleCommandArgs([]string{"all", "--max-iterations", "2"})
	if err != nil {
		t.Fatal(err)
	}
	if maxRuns != 2 || note != "all" {
		t.Fatalf("parse args got maxRuns=%d note=%q", maxRuns, note)
	}
}

func TestNormalizePastedTextJoinsLines(t *testing.T) {
	got := normalizePastedText("I want to build a tiny dependency-free project from scratch.\nMake it runnable.\n\nAdd tests.")
	want := "I want to build a tiny dependency-free project from scratch. Make it runnable. Add tests."
	if got != want {
		t.Fatalf("normalizePastedText got %q want %q", got, want)
	}
}

func TestCleanCodexExecOutputReturnsFinalAnswer(t *testing.T) {
	raw := strings.Join([]string{
		"Reading additional input from stdin...",
		"OpenAI Codex v0.137.0",
		"user",
		"prompt text",
		"codex",
		"I will inspect files.",
		"exec",
		"rg --files",
		"hook: Stop",
		"tok" + "ens used",
		"21,091",
		"Here is the clear coordinator reply.",
		"",
		"What should it do?",
	}, "\n")
	got := cleanInteractiveAgentOutput("codex", raw)
	want := "Here is the clear coordinator reply.\n\nWhat should it do?"
	if got != want {
		t.Fatalf("cleanInteractiveAgentOutput got:\n%q\nwant:\n%q", got, want)
	}
	reply := cleanInteractiveAgentReply("codex", raw)
	if reply.Usage != "21,091 tokens" {
		t.Fatalf("usage got %q", reply.Usage)
	}
}

func TestCleanInteractiveAgentOutputHidesAgentsRecordOutput(t *testing.T) {
	raw := strings.Join([]string{
		"Reading additional input from stdin...",
		"What should this project do?",
		"Aborting operation...",
		`2026-06-11T12:03:39.367911Z  WARN codex_core_plugins::manifest: ignoring interface.defaultPrompt[0]: prompt must be at most 128 characters path=/home/user/.codex/plugin.json`,
		"handoff to: implementer",
		"path: tasks/example/handoffs/file.md",
	}, "\n")
	got := cleanInteractiveAgentOutput("custom", raw)
	want := "What should this project do?"
	if got != want {
		t.Fatalf("cleanInteractiveAgentOutput got %q want %q", got, want)
	}
}

func TestCleanInteractiveAgentReplyExtractsTokenUsage(t *testing.T) {
	raw := strings.Join([]string{
		"Here is the answer.",
		"",
		"Token usage: total=10,626 input=10,609 output=17",
	}, "\n")
	reply := cleanInteractiveAgentReply("claude", raw)
	if reply.Text != "Here is the answer." {
		t.Fatalf("reply text got %q", reply.Text)
	}
	if reply.Usage != "total=10,626 input=10,609 output=17" {
		t.Fatalf("usage got %q", reply.Usage)
	}
}

func TestPrintInteractiveRoleRunResultFallsBackToTaskProgress(t *testing.T) {
	var out bytes.Buffer
	result := roleRunResult{
		Role:        "implementer",
		Agent:       "agent",
		AgentOutput: "fixed finding: tasks/example/findings/cache.md\nhandoff to: reviewer\npath: tasks/example/handoffs/reviewer.md\nToken usage: input=7 output=3 cache_read=11",
		Before: loopState{NextRole: "implementer", Stats: taskStats{
			Handoffs:     3,
			FindingsOpen: 4,
		}},
		After: loopState{NextRole: "reviewer", Stats: taskStats{
			Handoffs:        4,
			LatestHandoffTo: "reviewer",
			FindingsOpen:    0,
			FindingsFixed:   4,
		}},
	}
	printInteractiveRoleRunResult(&out, result)
	got := ansiEscapes.ReplaceAllString(out.String(), "")
	for _, want := range []string{
		"Handoff recorded for reviewer.",
		"Finding fixed (4 fixed).",
		"Usage: input=7 output=3 cache_read=11",
		"Next: Reviewer",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive result missing %q, got:\n%s", want, got)
		}
	}
}

func TestPrintInteractiveRoleHeaderUsesStyledTitle(t *testing.T) {
	var out bytes.Buffer
	printInteractiveRoleHeader(&out, "reviewer")
	got := ansiEscapes.ReplaceAllString(out.String(), "")
	if !strings.Contains(got, "Reviewer") {
		t.Fatalf("role header missing title:\n%s", got)
	}
	for _, unwanted := range []string{"##", "--------"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("role header should not render %q:\n%s", unwanted, got)
		}
	}
}

func TestPrintLoopStateOmitsStaleTaskNextAtHumanBoundary(t *testing.T) {
	var out bytes.Buffer
	printLoopState(&out, loopState{
		Task: activeTask{
			Title: "Tiny habits CLI",
			Path:  "tasks/2026-06-12-001-tiny-habits-cli",
		},
		Stats: taskStats{
			Next:             "Reviewer should verify the cache artifacts are gone.",
			FindingsVerified: 4,
			Handoffs:         19,
			Verification:     2,
		},
		NextRole:   "human",
		NextAction: "approve archive, commit, or next task",
		Boundary:   "human approval required",
	})
	got := out.String()
	for _, want := range []string{
		"next role: human",
		"next action: approve archive, commit, or next task",
		"boundary: human approval required",
		"findings: open=0 fixed=0 verified=4",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("loop state missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Reviewer should verify") {
		t.Fatalf("human boundary should not show stale task next:\n%s", got)
	}
}

func TestRenderTerminalMarkdownFormatsMarkdown(t *testing.T) {
	rendered, err := renderTerminalMarkdown("## What it does\n\n- **Task** routing\n\n| Concept | What it is |\n| --- | --- |\n| Task | Scoped work |\n", 80)
	if err != nil {
		t.Fatal(err)
	}
	plain := ansiEscapes.ReplaceAllString(rendered, "")
	for _, want := range []string{"What it does", "Task", "Concept", "Scoped work"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("rendered markdown missing %q:\n%s", want, plain)
		}
	}
}

func TestInteractiveRunHeaderWriterOnlyShowsRunPointers(t *testing.T) {
	var out bytes.Buffer
	writer := interactiveRunHeaderWriter{out: &out}
	raw := strings.Join([]string{
		"run id: 2026-06-11T120337Z-reviewer",
		"run log: .agents/runs/logs/2026-06-11T120337Z-reviewer.log",
		"Reading additional input from stdin...",
		"OpenAI Codex v0.137.0",
		`2026-06-11T12:03:39.367911Z  WARN codex_core_plugins::manifest: ignoring interface.defaultPrompt[0]: prompt must be at most 128 characters`,
		"```agents-progress",
		`{"status":"running checks","detail":"verifying tests and task records"}`,
		"```",
		"reviewer answer",
		"",
	}, "\n")
	if _, err := writer.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"run: 2026-06-11T120337Z-reviewer",
		"log: .agents/runs/logs/2026-06-11T120337Z-reviewer.log",
		"- Running checks: Verifying tests and task records",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("header writer missing %q, got:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"OpenAI Codex", "128 characters", "reviewer answer"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("header writer should hide %q, got:\n%s", unwanted, got)
		}
	}
}

func TestCleanInteractiveAgentOutputRemovesProgressBlocks(t *testing.T) {
	raw := strings.Join([]string{
		"```agents-progress",
		`{"status":"Editing files","detail":"Updating parser"}`,
		"```",
		"Implemented todo CLI.",
	}, "\n")
	got := cleanInteractiveAgentOutput("agent", raw)
	if got != "Implemented todo CLI." {
		t.Fatalf("progress block should be removed from final output, got %q", got)
	}
}

func TestProgressWriterSuppressesProviderOutput(t *testing.T) {
	var out bytes.Buffer
	writer := newProgressWriter(&out, "coordinator is thinking")
	if n, err := writer.Write([]byte("raw provider transcript")); err != nil || n != len("raw provider transcript") {
		t.Fatalf("progress writer Write n=%d err=%v", n, err)
	}
	if strings.Contains(out.String(), "raw provider transcript") {
		t.Fatalf("progress writer should not echo provider output, got %q", out.String())
	}
}

func TestProgressWriterDedupesSuccessiveProgress(t *testing.T) {
	var out bytes.Buffer
	writer := newProgressWriter(&out, "coordinator is thinking")
	block := strings.Join([]string{
		"```agents-progress",
		`{"status":"Routing to implementer","detail":"Main CLI work is complete; implementer should fix open cache-file findings before final review"}`,
		"```",
		"```agents-progress",
		`{"status":"Routing to implementer","detail":"Main CLI work is complete; implementer should fix open cache-file findings before final review"}`,
		"```",
		"```agents-progress",
		`{"status":"Checking context","detail":"Reading the latest task state"}`,
		"```",
		"```agents-progress",
		`{"status":"Routing to implementer","detail":"Main CLI work is complete; implementer should fix open cache-file findings before final review"}`,
		"```",
		"",
	}, "\n")
	if _, err := writer.Write([]byte(block)); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if count := strings.Count(got, "Routing to implementer"); count != 2 {
		t.Fatalf("expected only successive duplicate progress to be suppressed, count=%d output=%q", count, got)
	}
}

func TestInteractiveRunHeaderWriterDedupesSuccessiveProgress(t *testing.T) {
	var out bytes.Buffer
	writer := interactiveRunHeaderWriter{out: &out}
	block := strings.Join([]string{
		"```agents-progress",
		`{"status":"Running checks","detail":"Executing focused tests"}`,
		"```",
		"```agents-progress",
		`{"status":"Running checks","detail":"Executing focused tests"}`,
		"```",
		"```agents-progress",
		`{"status":"Reviewing files","detail":"Reading implementation"}`,
		"```",
		"```agents-progress",
		`{"status":"Running checks","detail":"Executing focused tests"}`,
		"```",
		"",
	}, "\n")
	if _, err := writer.Write([]byte(block)); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if count := strings.Count(got, "Running checks"); count != 2 {
		t.Fatalf("expected only successive duplicate progress to be suppressed, count=%d output=%q", count, got)
	}
}

func TestCoordinatorDirectiveParsesAndRemovesHandoffBlock(t *testing.T) {
	raw := "Ready to build.\n\n```agents-handoff\nrole: implementer\nready: true\ntext: Build the todo CLI.\nInclude README.\n```\n"
	directive, ok := parseCoordinatorDirective(raw)
	if !ok {
		t.Fatal("expected directive to parse")
	}
	if directive.Role != "implementer" {
		t.Fatalf("role got %q", directive.Role)
	}
	if !directive.Ready {
		t.Fatal("expected ready directive")
	}
	if directive.Text != "Build the todo CLI.\nInclude README." {
		t.Fatalf("text got %q", directive.Text)
	}
	if got := removeCoordinatorDirective(raw); got != "Ready to build." {
		t.Fatalf("removeCoordinatorDirective got %q", got)
	}
}

func TestCoordinatorDirectiveParsesJSONHandoffBlock(t *testing.T) {
	raw := "Ready.\n\n```agents-handoff\n{\"role\":\"implementer\",\"ready\":true,\"text\":\"Build the count command.\"}\n```\n"
	directive, ok := parseCoordinatorDirective(raw)
	if !ok {
		t.Fatal("expected directive to parse")
	}
	if directive.Role != "implementer" || !directive.Ready || directive.Text != "Build the count command." {
		t.Fatalf("unexpected directive: %+v", directive)
	}
	if cleaned := removeCoordinatorDirective(raw); cleaned != "Ready." {
		t.Fatalf("cleaned got %q", cleaned)
	}
}

func TestVerificationDirectiveParsesAndRecords(t *testing.T) {
	raw := "Looks clean.\n\n```agents-verify\n{\"text\":\"go test ./... passed\",\"cmd\":\"\"}\n```\n"
	directive, ok := parseVerificationDirective(raw)
	if !ok {
		t.Fatal("expected verification directive to parse")
	}
	if directive.Text != "go test ./... passed" || directive.Cmd != "" {
		t.Fatalf("unexpected directive: %+v", directive)
	}
	if cleaned := removeVerificationDirective(raw); cleaned != "Looks clean." {
		t.Fatalf("cleaned got %q", cleaned)
	}

	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := applyVerificationDirective(e, "reviewer", directive); err != nil {
			t.Fatal(err)
		}
		stats, err := readTaskStats(cwd, readActiveTask(cwd).Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Verification != 1 {
			t.Fatalf("verification count got %d", stats.Verification)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestCoordinatorCannotRecordVerificationDirective(t *testing.T) {
	raw := "Looks clean.\n\n```agents-verify\n{\"text\":\"tests passed\",\"cmd\":\"go test ./...\"}\n```\n"
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		_, err := applyRoleOutputDirectives(e, "coordinator", raw)
		if err == nil || !strings.Contains(err.Error(), "coordinator cannot record verification") {
			t.Fatalf("expected coordinator verification rejection, got %v", err)
		}
		stats, err := readTaskStats(cwd, readActiveTask(cwd).Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Verification != 0 {
			t.Fatalf("coordinator must not record verification, got %d", stats.Verification)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestNonExecutableVerificationDirectiveIsIgnored(t *testing.T) {
	for _, cmd := range []string{
		"(Not executable in this environment, verified manually)",
		"(Test execution could not be performed)",
	} {
		cmd := cmd
		t.Run(cmd, func(t *testing.T) {
			raw := "Looks clean.\n\n```agents-verify\n{\"text\":\"Manually inspected files.\",\"cmd\":\"" + cmd + "\"}\n```\n"
			code := withTempProcessEnv(t, func(home, cwd string) int {
				e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
				if _, err := openTask(e, []string{"Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
					t.Fatal(err)
				}
				cleaned, err := applyRoleOutputDirectives(e, "reviewer", raw)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(cleaned, "agents-verify") {
					t.Fatalf("directive should be removed from cleaned output:\n%s", cleaned)
				}
				stats, err := readTaskStats(cwd, readActiveTask(cwd).Path)
				if err != nil {
					t.Fatal(err)
				}
				if stats.Verification != 0 || stats.VerificationFail != 0 {
					t.Fatalf("non-executable verification must be ignored, stats=%+v", stats)
				}
				return 0
			})
			if code != 0 {
				t.Fatalf("withTempProcessEnv code=%d", code)
			}
		})
	}
}

func TestReviewerPromptAddsGeminiToolGuidance(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json"), agentDesc: "gemini (model gemini-2.5-flash-lite)"}
		task, err := openTask(e, []string{"Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := buildRolePrompt(e, loopState{Task: task, NextRole: "reviewer", NextAction: "review latest handoff"})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Gemini CLI note", "run_shell_command", "summarize the review without an `agents-verify` block"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("Gemini reviewer prompt missing %q:\n%s", want, prompt)
			}
		}
		if strings.Contains(prompt, `{"text":"specific checks performed and review result","cmd":"go test ./..."}`) {
			t.Fatalf("Gemini reviewer prompt should not include the generic verification directive:\n%s", prompt)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestCoordinatorPromptAvoidsCannedProgressAndAllowsReadOnlyRepoInspection(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Planning"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := buildRolePrompt(e, loopState{
			Task:       task,
			NextRole:   "coordinator",
			NextAction: "answer latest coordinator chat",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, unwanted := range []string{
			"Shaping scope",
			"Checking existing project context and missing constraints",
		} {
			if strings.Contains(prompt, unwanted) {
				t.Fatalf("coordinator prompt should not contain canned progress %q:\n%s", unwanted, prompt)
			}
		}
		for _, want := range []string{
			"Task record path: .agents/tasks/",
			"For greetings, thanks, or other small talk, answer briefly",
			"do not inspect the repository, summarize files, recommend code work, or emit progress",
			"Inspect the repository only when the user explicitly asks",
			"use read-only commands such as listing files, reading docs, and searching source",
			"produce or refine the task plan as compact, free-form Markdown",
			"do not require rigid section headings",
			"objective, repo-relative evidence, assumptions or open questions, implementation shape, validation, risks, and constraints",
			"If the plan is not ready for implementation",
			"repo-relative paths such as `README.md` or `.agents/tasks/...`",
			"do not print absolute machine-local paths",
			"Task record paths shown as `.agents/tasks/...` are inside the Agents state directory",
			"do not use canned or example status text",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("coordinator prompt missing %q:\n%s", want, prompt)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestApplyCoordinatorDirectiveWritesHandoffFromParent(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Brokered Handoff"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		directive := coordinatorDirective{Role: "implementer", Text: "Build the MVP.", Ready: true}
		if err := applyCoordinatorDirective(e, "coordinator", directive); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one handoff, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", task.Path, "handoffs", entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); !strings.Contains(got, "To: implementer") || !strings.Contains(got, "Build the MVP.") {
			t.Fatalf("unexpected handoff:\n%s", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestCoordinatorImplementerHandoffRequiresReady(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Planning Only"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		directive := coordinatorDirective{Role: "implementer", Text: "Maybe implement this later."}
		if err := applyCoordinatorDirective(e, "coordinator", directive); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("planning-only coordinator handoff should not route to implementer, got %d entries", len(entries))
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestCoordinatorReviewerHandoffRequiresReady(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Review Route"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		directive := coordinatorDirective{Role: "reviewer", Text: "Review the latest changes."}
		if err := applyCoordinatorDirective(e, "coordinator", directive); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("planning-only coordinator handoff should not route to reviewer, got %d entries", len(entries))
		}

		directive.Ready = true
		if err := applyCoordinatorDirective(e, "coordinator", directive); err != nil {
			t.Fatal(err)
		}
		entries, err = os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("ready coordinator handoff should route to reviewer, got %d entries", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", task.Path, "handoffs", entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); !strings.Contains(got, "To: reviewer") || !strings.Contains(got, "Review the latest changes.") {
			t.Fatalf("unexpected handoff:\n%s", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestCoordinatorImplementerHandoffRejectsPlaceholderText(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Planning Only"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		directive := coordinatorDirective{Role: "implementer", Text: "clear implementation request with context and verification", Ready: true}
		if err := applyCoordinatorDirective(e, "coordinator", directive); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("placeholder coordinator handoff should not route to implementer, got %d entries", len(entries))
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestApplyRoleOutputDirectivesBrokersReviewerHandoff(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Reviewer Broker"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		raw := "No findings.\n\n```agents-handoff\nrole: coordinator\ntext: Review approved. node --check passed.\n```\n"
		cleaned, err := applyRoleOutputDirectives(e, "reviewer", raw)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cleaned, "agents-handoff") {
			t.Fatalf("expected directive removed, got:\n%s", cleaned)
		}
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one handoff, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", task.Path, "handoffs", entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); !strings.Contains(got, "To: coordinator") || !strings.Contains(got, "Review approved") {
			t.Fatalf("unexpected handoff:\n%s", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestApplyRoleOutputDirectivesParsesJSONReviewerHandoff(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Reviewer Handoff"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		raw := "Implemented.\n\n```agents-handoff\n{\"role\":\"reviewer\",\"text\":\"Added count command and go test ./... passed.\"}\n```\n"
		cleaned, err := applyRoleOutputDirectives(e, "implementer", raw)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cleaned, "agents-handoff") {
			t.Fatalf("expected directive removed, got:\n%s", cleaned)
		}
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, "handoffs"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one handoff, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", task.Path, "handoffs", entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); !strings.Contains(got, "To: reviewer") || !strings.Contains(got, "Added count command") {
			t.Fatalf("unexpected handoff:\n%s", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestApplyRoleOutputDirectivesSkipsPlaceholderAndDuplicateVerification(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		raw := strings.Join([]string{
			"Prompt echo:",
			"```agents-verify",
			`{"text":"specific checks performed and review result","cmd":"go test ./..."}`,
			"```",
			"",
			"Provider answer:",
			"```agents-verify",
			`{"text":"python tests passed","cmd":""}`,
			"```",
			"",
			"Provider answer repeated:",
			"```agents-verify",
			`{"text":"python tests passed","cmd":""}`,
			"```",
		}, "\n")
		cleaned, err := applyRoleOutputDirectives(e, "reviewer", raw)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cleaned, "agents-verify") {
			t.Fatalf("expected directives removed, got:\n%s", cleaned)
		}
		stats, err := readTaskStats(cwd, task.Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Verification != 1 || stats.VerificationFail != 0 {
			t.Fatalf("verification stats got pass=%d fail=%d", stats.Verification, stats.VerificationFail)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestApplyRoleOutputDirectivesSkipsPlaceholderHandoff(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Implement"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		raw := "Echo.\n\n```agents-handoff\n{\"role\":\"reviewer\",\"text\":\"specific changes made and checks performed\"}\n```\n"
		cleaned, err := applyRoleOutputDirectives(e, "implementer", raw)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cleaned, "agents-handoff") {
			t.Fatalf("expected directive removed, got:\n%s", cleaned)
		}
		stats, err := readTaskStats(cwd, task.Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Handoffs != 0 {
			t.Fatalf("handoff count got %d", stats.Handoffs)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestTaskProgressLinesSummarizeStateChanges(t *testing.T) {
	before := taskStats{
		Next:         "decide next step",
		Handoffs:     1,
		FindingsOpen: 1,
	}
	after := taskStats{
		Next:             "review implementation",
		Handoffs:         2,
		LatestHandoffTo:  "reviewer",
		Verification:     1,
		VerificationFail: 1,
		FindingsOpen:     2,
		FindingsFixed:    1,
		FindingsVerified: 1,
	}
	got := strings.Join(taskProgressLines(before, after), "\n")
	for _, want := range []string{
		"Handoff recorded for Checking.",
		"Verification recorded.",
		"Verification failed.",
		"Finding added (2 open).",
		"Finding fixed (1 fixed).",
		"Finding verified (1 verified).",
		"Next: review implementation",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("progress lines missing %q:\n%s", want, got)
		}
	}
}

func TestInteractiveRequiresSlashForCommandsAndChatsWithCoordinator(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		input := strings.Join([]string{
			`status`,
			`I want to add todo labels, but I need help shaping the plan.`,
			`/status`,
			`/quit`,
			"",
		}, "\n")
		return runInteractive(bytes.NewBufferString(input), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"Started coordinator intake: status",
		"Sent to coordinator.",
		"active task: status",
		"records: decisions=0 handoffs=2 verification=0",
		"Goodbye.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive output missing %q, got:\n%s", want, got)
		}
	}
}

func TestInteractiveTTYChatRunsCoordinatorResponse(t *testing.T) {
	var out bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     true,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := initWorkspace(e, "share"); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(cwd, "coordinator.sh")
		body := "#!/bin/sh\nset -eu\nprintf 'Hi. What constraints or reference should I use?\\n'\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: agent\n  reviewer: codex\n  coordinator: " + script + " {prompt_file}\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := recordCoordinatorChat(e, "hi", &out); err != nil {
			t.Fatal(err)
		}
		if err := runCoordinatorChatResponse(e, &out); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	got := out.String()
	for _, want := range []string{
		"run id:",
		"run log: .agents/runs/logs/",
		"Coordinator is thinking",
		"Hi. What constraints or reference should I use?",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive coordinator response missing %q, got:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{
		"started intake:",
		"sent to coordinator",
		"handoff to:",
		"path:",
		"ran role:",
		"prompt:",
	} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("interactive coordinator response should hide %q, got:\n%s", unwanted, got)
		}
	}
}

func TestInteractiveTTYChatRunsCoordinatorWithOpenFindings(t *testing.T) {
	var out bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     true,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := initWorkspace(e, "share"); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Tiny Habits CLI"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addFinding(e, []string{"cache files remain", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(cwd, "coordinator.sh")
		body := "#!/bin/sh\nset -eu\nprintf 'You are in the active Tiny Habits task; next implementation should fix open findings.\\n'\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: agent\n  reviewer: codex\n  coordinator: " + script + " {prompt_file}\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := recordCoordinatorChat(e, "where am i", &out); err != nil {
			t.Fatal(err)
		}
		if err := runCoordinatorChatResponse(e, &out); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	got := out.String()
	if !strings.Contains(got, "You are in the active Tiny Habits task") {
		t.Fatalf("coordinator should answer even with open findings, got:\n%s", got)
	}
	if strings.Contains(got, "next role: implementer") {
		t.Fatalf("chat should not be replaced by loop state, got:\n%s", got)
	}
	if strings.Contains(got, "Ready for Implementer") {
		t.Fatalf("chat answer should not print a ready cue without an actionable handoff, got:\n%s", got)
	}
}

func TestInteractiveTTYChatRoutesButWaitsForRun(t *testing.T) {
	var out bytes.Buffer
	var runCwd string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		runCwd = cwd
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     true,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := initWorkspace(e, "share"); err != nil {
			t.Fatal(err)
		}
		coordinator := filepath.Join(cwd, "coordinator.sh")
		coordinatorBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"cat <<'EOF'",
			"Ready to build.",
			"",
			"```agents-handoff",
			"role: implementer",
			"ready: true",
			"text: Build the todo CLI.",
			"```",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(coordinator, []byte(coordinatorBody), 0o755); err != nil {
			t.Fatal(err)
		}
		implementer := filepath.Join(cwd, "implementer.sh")
		implementerBody := "#!/bin/sh\nset -eu\ntouch implemented-marker\nprintf 'implemented todo CLI\\n'\n"
		if err := os.WriteFile(implementer, []byte(implementerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: codex\n  coordinator: " + coordinator + " {prompt_file}\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := recordCoordinatorChat(e, "go on", &out); err != nil {
			t.Fatal(err)
		}
		if err := runCoordinatorChatResponse(e, &out); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	got := out.String()
	for _, want := range []string{
		"Ready to build.",
		"Ready for Implementer. Type /run to start.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive coordinator output missing %q, got:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"Implementer\n-----------", "implemented todo CLI", "running implementer...", "ran role: implementer", "agent output:", "prompt:"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("interactive coordinator output should wait for /run and hide %q, got:\n%s", unwanted, got)
		}
	}
	if _, err := os.Stat(filepath.Join(runCwd, "implemented-marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("implementer should not have run during coordinator chat, stat err=%v", err)
	}
}

func TestInteractiveReviewCommandRunsReviewerDirectly(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     true,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := initWorkspace(e, "share"); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Review Command"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Build it."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		reviewer := filepath.Join(cwd, "reviewer.sh")
		verificationPath := filepath.Join(".agents", task.Path, "verification", "2099-01-01T000000Z-review.md")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"mkdir -p " + shellQuote(filepath.Dir(verificationPath)),
			"cat > " + shellQuote(verificationPath) + " <<'EOF'",
			"# Verification: review",
			"",
			"Result: pass",
			"By: reviewer",
			"",
			"Review passed.",
			"EOF",
			"printf 'reviewer ran\\n'",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		coordinator := filepath.Join(cwd, "coordinator.sh")
		if err := os.WriteFile(coordinator, []byte("#!/bin/sh\nset -eu\ntouch coordinator-ran\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: agent\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: " + coordinator + " {prompt_file}\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		commandCode, done := handleInteractiveCommand("/review --max-iterations 1", &out, &errOut, e)
		if done {
			t.Fatal("/review should not exit interactive terminal")
		}
		if _, err := os.Stat(filepath.Join(cwd, "coordinator-ran")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("/review should not run coordinator, stat err=%v", err)
		}
		return commandCode
	})
	if code != 0 {
		t.Fatalf("/review code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	got := ansiEscapes.ReplaceAllString(out.String(), "")
	if !strings.Contains(got, "Reviewer") || !strings.Contains(got, "reviewer ran") {
		t.Fatalf("/review should run reviewer, got:\n%s", got)
	}
	if strings.Contains(got, "Coordinator is thinking") {
		t.Fatalf("/review should bypass coordinator chat, got:\n%s", got)
	}
}

func TestPrintInterruptHintIncludesActiveTask(t *testing.T) {
	var out bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Interruptible Session"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		printInterruptHint(&out, e)
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	got := out.String()
	for _, want := range []string{
		"Active task: Interruptible Session",
		"To continue this session, run agents",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interrupt hint missing %q, got:\n%s", want, got)
		}
	}
}

func TestInteractiveRunsSlashStartCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{
			cwd:       cwd,
			home:      home,
			isTTY:     false,
			trustPath: filepath.Join(home, ".agents", "trust.json"),
		}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		input := strings.Join([]string{
			`/start "Fix todo search" --ref BUG-44 "Fix uppercase todo matching and add tests"`,
			`/status`,
			`/quit`,
			"",
		}, "\n")
		return runInteractive(bytes.NewBufferString(input), &out, &errOut, e)
	})
	if code != 0 {
		t.Fatalf("runInteractive code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"started task: Fix todo search",
		"handoff to: implementer",
		"active task: Fix todo search",
		"records: decisions=0 handoffs=1 verification=0",
		"Goodbye.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive output missing %q, got:\n%s", want, got)
		}
	}
}

func TestParseCommandLine(t *testing.T) {
	got, err := parseCommandLine(`task open "Provider Driver Config" --ref PROVIDERS-1`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"task", "open", "Provider Driver Config", "--ref", "PROVIDERS-1"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("parseCommandLine got %#v want %#v", got, want)
	}
}

func TestParseCommandLineRejectsUnterminatedQuote(t *testing.T) {
	if _, err := parseCommandLine(`decision add "missing end`); err == nil {
		t.Fatalf("expected unterminated quote error")
	}
}

func TestTaskOpenCreatesChunksAndSetsActive(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		code := Run([]string{"task", "open", "Provider Driver Config", "--ref", "PROVIDERS-1"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		got := out.String()
		taskPath := "tasks/" + time.Now().UTC().Format("2006-01-02") + "-001-provider-driver-config--providers-1"
		for _, want := range []string{
			"opened task: Provider Driver Config",
			"task path: " + taskPath,
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("task open output missing %q, got:\n%s", want, got)
			}
		}
		taskMarkdown, err := os.ReadFile(filepath.Join(cwd, ".agents", taskPath, "task.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(taskMarkdown), "ref: PROVIDERS-1") {
			t.Fatalf("task.md missing ref, got:\n%s", taskMarkdown)
		}
		if strings.HasSuffix(string(taskMarkdown), "\n\n") {
			t.Fatalf("task.md should not end with a blank line, got:\n%s", taskMarkdown)
		}
		if active := readActiveTask(cwd); active.Title != "Provider Driver Config" {
			t.Fatalf("unexpected active task %+v", active)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run task open code=%d stderr=%s", code, errOut.String())
	}
}

func TestOpenTaskIncrementsSequenceForDate(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	e := env{cwd: repo, home: dir, trustPath: filepath.Join(dir, ".agents", "trust.json")}
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)
	first, err := openTask(e, []string{"First Task"}, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := openTask(e, []string{"Second Task"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if first.Path != "tasks/2026-06-05-001-first-task" {
		t.Fatalf("unexpected first path %q", first.Path)
	}
	if second.Path != "tasks/2026-06-05-002-second-task" {
		t.Fatalf("unexpected second path %q", second.Path)
	}
}

func TestTaskUseSwitchesActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		firstDir := filepath.Join(cwd, ".agents", "tasks", "2026-06-05-001-first")
		secondDir := filepath.Join(cwd, ".agents", "tasks", "2026-06-05-002-second")
		if err := os.MkdirAll(firstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(secondDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(firstDir, "task.md"), []byte("# First\n\nstatus: active\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secondDir, "task.md"), []byte("# Second\n\nstatus: active\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"task", "use", "tasks/2026-06-05-002-second"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run task use code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"active task: Second",
		"task path: tasks/2026-06-05-002-second",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("task use output missing %q, got:\n%s", want, got)
		}
	}
}

func TestTaskUseRejectsEscapingPath(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"task", "use", "../outside"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected escaping task use to fail")
	}
	if !strings.Contains(errOut.String(), "stay inside .agents") {
		t.Fatalf("expected escaping path error, got %q", errOut.String())
	}
}

func TestDecisionAddWritesChunkUnderActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		task, err := openTask(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"Task With Decision"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"decision", "add", "Reviewers do not edit code"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		decisionDir := filepath.Join(cwd, ".agents", task.Path, "decisions")
		entries, err := os.ReadDir(decisionDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one decision, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(decisionDir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"# Decision: Reviewers do not edit code",
			"Status: proposed",
			"Reviewers do not edit code",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("decision missing %q, got:\n%s", want, got)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run decision add code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "decision: Reviewers do not edit code") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestDecisionAddRequiresActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"decision", "add", "A decision"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected decision add without active task to fail")
	}
	if !strings.Contains(errOut.String(), "no active task") {
		t.Fatalf("expected active task error, got %q", errOut.String())
	}
}

func TestHandoffWritesChunkUnderActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		task, err := openTask(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"Task With Handoff"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"handoff", "--to", "reviewer", "Please review the task lifecycle commands."}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		handoffDir := filepath.Join(cwd, ".agents", task.Path, "handoffs")
		entries, err := os.ReadDir(handoffDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one handoff, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(handoffDir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"# Handoff: reviewer",
			"To: reviewer",
			"Please review the task lifecycle commands.",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("handoff missing %q, got:\n%s", want, got)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run handoff code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "handoff to: reviewer") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestHandoffRequiresTo(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"handoff", "Please review this."}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected handoff without --to to fail")
	}
	if !strings.Contains(errOut.String(), "--to is required") {
		t.Fatalf("expected --to error, got %q", errOut.String())
	}
}

func TestFindingAddWritesOpenFinding(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		task, err := openTask(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"Task With Finding"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"finding", "add", "fetch failure is ignored", "--severity", "high"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		findingDir := filepath.Join(cwd, ".agents", task.Path, "findings")
		entries, err := os.ReadDir(findingDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected one finding, got %d", len(entries))
		}
		data, err := os.ReadFile(filepath.Join(findingDir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"# Finding: fetch failure is ignored",
			"Status: open",
			"Severity: high",
			"fetch failure is ignored",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("finding missing %q, got:\n%s", want, got)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run finding add code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "finding: fetch failure is ignored") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestFindingFixAndVerifyUpdateStatus(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		task, err := openTask(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"Task With Finding"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		record, err := addFinding(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"fetch failure is ignored"}, time.Date(2026, 6, 5, 11, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Base(record.Path)
		if code := Run([]string{"finding", "fix", base, "--by", "implementer"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			return code
		}
		if code := Run([]string{"finding", "verify", record.Path, "--by", "reviewer", "--evidence", "reran focused tests"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			return code
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", record.Path))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"Status: verified",
			"## Fixed",
			"By: implementer",
			"## Verification",
			"By: reviewer",
			"Evidence: reran focused tests",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("updated finding missing %q, got:\n%s", want, got)
			}
		}
		if task.Path == "" {
			t.Fatal("task should exist")
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run finding fix/verify code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "fixed finding:") || !strings.Contains(out.String(), "verified finding:") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestFindingAddRejectsInvalidSeverity(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		if _, err := openTask(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"finding", "add", "bad thing", "--severity", "urgent"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected invalid severity to fail")
	}
	if !strings.Contains(errOut.String(), "severity must be") {
		t.Fatalf("expected severity error, got %q", errOut.String())
	}
}

func TestFindingRequiresActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"finding", "add", "A finding"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected finding add without active task to fail")
	}
	if !strings.Contains(errOut.String(), "no active task") {
		t.Fatalf("expected active task error, got %q", errOut.String())
	}
}

func TestFindingUpdateRejectsEscapingPath(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		if _, err := openTask(env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}, []string{"Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"finding", "fix", "../outside"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected escaping finding path to fail")
	}
	if !strings.Contains(errOut.String(), "stay inside active task findings") {
		t.Fatalf("expected escaping path error, got %q", errOut.String())
	}
}

func TestArchiveSummarizesAndPrunesActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Archive Me"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addDecision(e, []string{"Keep durable decisions"}, time.Date(2026, 6, 5, 10, 5, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Review before archive"}, time.Date(2026, 6, 5, 10, 6, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", task.Path, "scope.md"), []byte("# Scope\n\n- keep durable outcome\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", task.Path, "status.md"), []byte("# Status\n\nImplemented:\n\n- archive keeps useful summaries\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		openFinding, err := addFinding(e, []string{"open issue", "--severity", "high"}, time.Date(2026, 6, 5, 10, 7, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		verifiedFinding, err := addFinding(e, []string{"verified issue"}, time.Date(2026, 6, 5, 10, 8, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := updateFindingStatus(e, []string{verifiedFinding.Path, "--by", "implementer"}, "fixed", "Fixed", time.Date(2026, 6, 5, 10, 8, 30, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := updateFindingStatus(e, []string{verifiedFinding.Path, "--by", "reviewer"}, "verified", "Verification", time.Date(2026, 6, 5, 10, 9, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}

		code := Run([]string{"archive"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		archiveDir := filepath.Join(cwd, ".agents", "archive", filepath.Base(task.Path))
		summary, err := os.ReadFile(filepath.Join(archiveDir, "summary.md"))
		if err != nil {
			t.Fatal(err)
		}
		got := string(summary)
		for _, want := range []string{
			"# Archive Me",
			"status: archived",
			"- decisions: 1",
			"- handoffs: 1",
			"- findings open: 1",
			"- findings verified: 1",
			"## Scope",
			"- keep durable outcome",
			"## Final Status",
			"- archive keeps useful summaries",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("archive summary missing %q, got:\n%s", want, got)
			}
		}
		if _, err := os.Stat(filepath.Join(cwd, ".agents", task.Path)); !os.IsNotExist(err) {
			t.Fatalf("expected live task to be pruned, stat err=%v", err)
		}
		if active := readActiveTask(cwd); active.Path != "" {
			t.Fatalf("expected active task to be cleared, got %+v", active)
		}
		if _, err := os.Stat(filepath.Join(archiveDir, "decisions", "2026-06-05T100500Z-keep-durable-decisions.md")); err != nil {
			t.Fatalf("expected decision to be copied, err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(archiveDir, "findings", filepath.Base(openFinding.Path))); err != nil {
			t.Fatalf("expected open finding to be preserved, err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(archiveDir, "findings", filepath.Base(verifiedFinding.Path))); !os.IsNotExist(err) {
			t.Fatalf("expected verified finding not to be copied, err=%v", err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("Run archive code=%d stderr=%s", code, errOut.String())
	}
	gotOut := out.String()
	for _, want := range []string{
		"archived task: Archive Me",
		"archive path: archive/2026-06-05-001-archive-me",
		"preserved decisions: 1",
		"preserved findings: 1",
		"unresolved findings: 1",
	} {
		if !strings.Contains(gotOut, want) {
			t.Fatalf("archive output missing %q, got:\n%s", want, gotOut)
		}
	}
}

func TestArchiveRequiresActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"archive"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected archive without active task to fail")
	}
	if !strings.Contains(errOut.String(), "no active task") {
		t.Fatalf("expected active task error, got %q", errOut.String())
	}
}

func TestArchiveScopePlaceholderIgnoresMarkdownListMarkers(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		placeholder bool
	}{
		{name: "plain placeholder", body: "define scope", placeholder: true},
		{name: "unordered bullet placeholder", body: "- define scope", placeholder: true},
		{name: "ordered list placeholder", body: "1. define scope", placeholder: true},
		{name: "task list placeholder", body: "- [ ] define scope", placeholder: true},
		{name: "meaningful bullet", body: "- preserve archive summary fallback behavior", placeholder: false},
		{name: "mixed meaningful list", body: "- define scope\n- preserve archive summaries", placeholder: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := archiveScopePlaceholder(tt.body); got != tt.placeholder {
				t.Fatalf("archiveScopePlaceholder(%q) = %v, want %v", tt.body, got, tt.placeholder)
			}
		})
	}
}

func TestArchiveSummaryFallsBackFromPlaceholderScopeToDurableChunks(t *testing.T) {
	var cwdSeen string
	var taskPath string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		cwdSeen = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Archive Placeholder Scope"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		taskPath = task.Path
		taskDir := filepath.Join(cwd, ".agents", task.Path)
		if err := os.WriteFile(filepath.Join(taskDir, "scope.md"), []byte("# Scope\n\n- define scope\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Implement archive summaries from durable task records"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addDecision(e, []string{"Archive summaries should prefer durable task chunks over run logs"}, time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := addVerification(e, []string{"reviewer checked archive summary behavior", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 3, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := archiveActiveTask(e, time.Date(2026, 6, 5, 11, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatal("archive setup failed")
	}
	summary, err := os.ReadFile(filepath.Join(cwdSeen, ".agents", "archive", filepath.Base(taskPath), "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(summary)
	for _, want := range []string{
		"## Scope",
		"Recent handoffs:",
		"Implement archive summaries from durable task records",
		"Decisions:",
		"Archive summaries should prefer durable task chunks over run logs",
		"## Reviewer Verification",
		"reviewer checked archive summary behavior",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("archive summary missing %q, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "define scope") {
		t.Fatalf("archive summary should omit placeholder scope, got:\n%s", got)
	}
}

func TestArchiveSummarySanitizesLocalPathsAndCacheCommands(t *testing.T) {
	var cwdSeen string
	var taskPath string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		cwdSeen = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Archive Sanitized"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		taskPath = task.Path
		taskDir := filepath.Join(cwd, ".agents", task.Path)
		scope := "# Scope\n\n- Update archive code in /Users/alice/src/private/agents/internal/app/app.go\n"
		if err := os.WriteFile(filepath.Join(taskDir, "scope.md"), []byte(scope), 0o644); err != nil {
			t.Fatal(err)
		}
		status := "# Status\n\nRan GOCACHE=/private/var/folders/xx/agents-cache go test ./... and inspected /private/tmp/agents-scratch/log.txt\n"
		if err := os.WriteFile(filepath.Join(taskDir, "status.md"), []byte(status), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := addVerification(e, []string{"checked /home/bob/work/private-repo with GOBIN=/Users/bob/go/bin", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := archiveActiveTask(e, time.Date(2026, 6, 5, 11, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatal("archive setup failed")
	}
	summary, err := os.ReadFile(filepath.Join(cwdSeen, ".agents", "archive", filepath.Base(taskPath), "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(summary)
	for _, forbidden := range []string{"/Users/alice", "/Users/bob", "/home/bob", "/private/tmp", "/private/var/folders", "/private[temp path]", "/tmp/agents-scratch", "/var/folders/xx", "GOCACHE=/", "GOBIN=/"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("archive summary leaked %q:\n%s", forbidden, got)
		}
	}
	for _, want := range []string{"[local path]", "[temp path]", "[cache env]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("archive summary missing sanitized marker %q:\n%s", want, got)
		}
	}
}

func TestRunRoutesOpenFindingsToImplementer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Loop Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addFinding(e, []string{"open issue"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"next role: implementer",
		"next action: fix open findings",
		"findings: open=1 fixed=0 verified=0",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("run output missing %q, got:\n%s", want, got)
		}
	}
}

func TestReviewerFindingRoutesNextRoleToImplementer(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Review Finds Issue"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Please review the implementation", "--by", "implementer"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addFinding(e, []string{"smoke command shadows a read-only shell variable", "--severity", "medium", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "implementer" || state.NextAction != "fix open findings" {
			t.Fatalf("reviewer finding should route back to implementer, got %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestRunJSONRoutesOpenFindingsToImplementer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Loop JSON Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addFinding(e, []string{"open issue"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--json"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run --json code=%d stderr=%s", code, errOut.String())
	}
	var got loopJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("run JSON should decode: %v\n%s", err, out.String())
	}
	if got.Task == nil || got.NextRole != "implementer" || got.NextAction != "fix open findings" || got.Task.Findings.Open != 1 {
		t.Fatalf("unexpected run JSON: %+v", got)
	}
}

func TestRunJSONRejectsUnknownFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"run", "--later"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatal("expected run with unknown flag to fail")
	}
	if !strings.Contains(errOut.String(), "unknown flag --later") {
		t.Fatalf("expected unknown flag error, got %q", errOut.String())
	}
}

func TestRunRoutesFixedFindingsToReviewer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Loop Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		finding, err := addFinding(e, []string{"fixed issue"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := updateFindingStatus(e, []string{finding.Path}, "fixed", "Fixed", time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "next role: reviewer") || !strings.Contains(out.String(), "verify fixed findings independently") {
		t.Fatalf("unexpected run output:\n%s", out.String())
	}
}

func TestRunRoutesHandoffToImplementerToImplementer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Loop Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Please implement this task"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"next role: implementer",
		"next action: act on latest handoff",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("run output missing %q, got:\n%s", want, got)
		}
	}
}

func TestPlanShowApproveAndClear(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Plan Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"plan", "draft", "Replace plan revise with refine"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("plan draft code=%d stderr=%s", code, errOut.String())
		}
		plan, err := readActiveTaskPlan(e)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan.Text, "Replace plan revise with refine") {
			t.Fatalf("plan missing objective:\n%s", plan.Text)
		}
		if code := Run([]string{"plan", "show"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("plan show code=%d stderr=%s", code, errOut.String())
		}
		if code := Run([]string{"plan", "approve"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("plan approve code=%d stderr=%s", code, errOut.String())
		}
		status, err := statusPayload(e)
		if err != nil {
			t.Fatal(err)
		}
		if status.ActiveTask == nil || status.ActiveTask.Plan != "approved" {
			t.Fatalf("expected approved plan in status JSON, got %+v", status.ActiveTask)
		}
		if code := Run([]string{"plan", "clear"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("plan clear code=%d stderr=%s", code, errOut.String())
		}
		plan, err = readActiveTaskPlan(e)
		if err != nil {
			t.Fatal(err)
		}
		if plan.State != planStateMissing {
			t.Fatalf("expected missing plan after clear, got %+v", plan)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	got := out.String()
	for _, want := range []string{"plan: draft", "plan: approved", "cleared: tasks/"} {
		if !strings.Contains(got, want) {
			t.Fatalf("plan output missing %q, got:\n%s", want, got)
		}
	}
}

func TestPlanRefineRefusesAutomaticSynthesisAndPreservesPlan(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Plan Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"plan", "draft", "Replace plan revise with refine"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("plan draft code=%d stderr=%s", code, errOut.String())
		}
		before, err := readActiveTaskPlan(e)
		if err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"plan", "refine", "Rename the command everywhere and reject the old revise subcommand."}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 1 {
			t.Fatalf("plan refine code=%d, want 1; stdout=%s stderr=%s", code, out.String(), errOut.String())
		}
		after, err := readActiveTaskPlan(e)
		if err != nil {
			t.Fatal(err)
		}
		if after.Text != before.Text || after.State != before.State {
			t.Fatalf("plan refine should not mutate free-form plan\nbefore=%+v\nafter=%+v", before, after)
		}
		if strings.Contains(after.Text, "Rename the command everywhere") {
			t.Fatalf("plan refine persisted feedback instead of refusing synthesis:\n%s", after.Text)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	gotErr := errOut.String()
	for _, want := range []string{
		"agents: plan refine: automatic refinement of free-form plans is not supported",
		".agents/tasks/",
		"agents plan draft \"<full refined plan>\"",
	} {
		if !strings.Contains(gotErr, want) {
			t.Fatalf("plan refine stderr missing %q, got:\n%s", want, gotErr)
		}
	}
}

func TestPlanReviseIsNotAccepted(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Plan Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"plan", "revise", "old spelling"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 2 {
		t.Fatalf("plan revise code=%d, want 2; stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "unknown plan command: revise") {
		t.Fatalf("unexpected stderr for revise:\n%s", errOut.String())
	}
}

func TestPlanDraftWritesCompactSubstantiveScaffold(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Plan Draft"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"plan", "draft", "Make plan mode substantive"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("plan draft code=%d stderr=%s", code, errOut.String())
		}
		plan, err := readActiveTaskPlan(e)
		if err != nil {
			t.Fatal(err)
		}
		if plan.State != planStateDraft {
			t.Fatalf("expected draft plan, got %+v", plan)
		}
		for _, want := range []string{
			"Make plan mode substantive",
			"concise, editable Markdown rather than filling out a form",
			"repo-relative evidence",
			"assumptions, open questions, or decisions still needed",
			"implementation shape",
			"validation",
			"risks, trade-offs, and constraints",
		} {
			if !strings.Contains(plan.Text, want) {
				t.Fatalf("draft plan missing %q:\n%s", want, plan.Text)
			}
		}
		for _, unwanted := range []string{
			"## Objective",
			"## Evidence",
			"## Clarifications",
			"## Slices",
			"## Execution Constraints",
			"TODO:",
		} {
			if strings.Contains(plan.Text, unwanted) {
				t.Fatalf("draft plan should feel free-form, found %q:\n%s", unwanted, plan.Text)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	if !strings.Contains(out.String(), "plan: draft") || !strings.Contains(out.String(), "updated: tasks/") {
		t.Fatalf("unexpected plan draft output:\n%s", out.String())
	}
}

func TestRolePromptBoundsLongPlanContent(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Long Plan"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		longPlan := strings.Join([]string{
			"Keep the plan compact while allowing free-form narrative.",
			"",
			strings.Repeat("substantive detail\n", 400),
			"Risk that must stay visible.",
			"",
			"Do not hide this required constraint.",
		}, "\n")
		if _, err := writeActiveTaskPlan(e, []string{longPlan}, planStateApproved); err != nil {
			t.Fatal(err)
		}
		for _, role := range []string{"implementer", "reviewer"} {
			prompt, err := buildRolePrompt(e, loopState{
				Task:       task,
				NextRole:   role,
				NextAction: "act on latest handoff",
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"State: approved",
				"Plan middle sections compacted for prompt budget",
				"Plan truncated for prompt budget",
				"Risk that must stay visible.",
				"Do not hide this required constraint.",
			} {
				if !strings.Contains(prompt, want) {
					t.Fatalf("%s prompt missing %q:\n%s", role, want, prompt)
				}
			}
			if strings.Count(prompt, "substantive detail") > 300 {
				t.Fatalf("%s plan was not bounded enough, count=%d", role, strings.Count(prompt, "substantive detail"))
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestDraftPlanRoutesImplementerHandoffToReviewerPlanReview(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Plan Boundary"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Build it."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := writeActiveTaskPlan(e, []string{"Draft plan that needs approval."}, planStateDraft); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--json"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run --json code=%d stderr=%s", code, errOut.String())
	}
	var got loopJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("run JSON should decode: %v\n%s", err, out.String())
	}
	if got.NextRole != "reviewer" || got.NextAction != "review plan before implementation" || got.Boundary != "plan approval required" {
		t.Fatalf("unexpected loop state: %+v", got)
	}
	if got.Task == nil || got.Task.Plan != "draft" {
		t.Fatalf("expected draft plan in loop JSON, got %+v", got.Task)
	}
}

func TestStalePlanRoutesImplementationToReviewerPlanReview(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Stale Plan Boundary"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Build it."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := writeActiveTaskPlan(e, []string{"Stale plan that needs reviewer attention."}, planStateStale); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "reviewer" || state.NextAction != "review plan before implementation" || state.Boundary != "plan approval required" {
			t.Fatalf("unexpected loop state: %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestReviewerPromptExplainsPlanReviewGate(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Plan Review Prompt"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writeActiveTaskPlan(e, []string{"Review this plan before implementation."}, planStateDraft); err != nil {
			t.Fatal(err)
		}
		prompt, err := buildRolePrompt(e, loopState{
			Task:       task,
			NextRole:   "reviewer",
			NextAction: "review plan before implementation",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"This is a plan review gate before implementation",
			"record findings against the plan",
			"The human must still approve the plan before implementation proceeds",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("reviewer prompt missing %q:\n%s", want, prompt)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func writeTestPlanAt(t *testing.T, cwd, activePath, state, text string, updated time.Time) {
	t.Helper()
	taskDir := filepath.Join(cwd, stateDir, activePath)
	body := fmt.Sprintf("# Plan\n\nState: %s\nUpdated: %s\n\n%s\n", state, updated.UTC().Format(time.RFC3339), text)
	if err := os.WriteFile(filepath.Join(taskDir, "plan.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPassingPlanReviewStopsForHumanPlanApproval(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Plan Review Approval"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Build it after the plan is ready."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		writeTestPlanAt(t, cwd, task.Path, planStateDraft, "Plan reviewed before implementation.", time.Date(2026, 6, 5, 10, 1, 30, 0, time.UTC))
		if _, _, err := addVerification(e, []string{"reviewer checked plan readiness", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "human" || state.NextAction != "approve reviewed plan before implementation" || state.Boundary != "plan approval required" {
			t.Fatalf("unexpected loop state before approval: %+v", state)
		}
		if _, err := approveActiveTaskPlan(e); err != nil {
			t.Fatal(err)
		}
		state, err = analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "implementer" || state.NextAction != "act on latest handoff" {
			t.Fatalf("approved reviewed plan should return to implementation, got %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestPlanReviewEvidenceMustBeNewerThanPlanRevision(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Plan Review Freshness"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Build it after plan review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := addVerification(e, []string{"reviewed the earlier plan", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		writeTestPlanAt(t, cwd, task.Path, planStateDraft, "Newer plan that has not been reviewed.", time.Date(2026, 6, 5, 10, 3, 0, 0, time.UTC))
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "reviewer" || state.NextAction != "review plan before implementation" || state.Boundary != "plan approval required" {
			t.Fatalf("stale plan-review evidence must route back to reviewer, got %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestRunRoutesHandoffToCoordinatorToCoordinator(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Planning Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "coordinator", "Help me turn this into a clear plan"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"next role: coordinator",
		"next action: continue intake and planning",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("run output missing %q, got:\n%s", want, got)
		}
	}
}

func TestRunRoutesHandoffToReviewerToReviewer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Loop Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Please review this task"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "next role: reviewer") || !strings.Contains(out.String(), "review latest handoff") {
		t.Fatalf("unexpected run output:\n%s", out.String())
	}
}

func TestGoContinueUsesActiveTaskAndCurrentNextRole(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Tiny Habits CLI"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		verificationPath := filepath.Join(".agents", task.Path, "verification", "2099-01-01T000000Z-review.md")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"mkdir -p " + shellQuote(filepath.Dir(verificationPath)),
			"cat > " + shellQuote(verificationPath) + " <<'EOF'",
			"# Verification: review",
			"",
			"Result: pass",
			"By: reviewer",
			"",
			"Review passed.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: agent\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"go", "--continue", "--plain", "--max-iterations", "2", "Review the implemented habit tracker."}, bytes.NewBuffer(nil), &out, &errOut)
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", "tasks"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("go --continue should not open a new task, got %d tasks", len(entries))
		}
		return code
	})
	if code != 0 {
		t.Fatalf("Run go --continue code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	got := out.String()
	for _, want := range []string{
		"task: Tiny Habits CLI",
		"running reviewer...",
		"human approval required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("go --continue output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "task: Review the implemented habit tracker.") {
		t.Fatalf("go --continue opened a task from continuation text:\n%s", got)
	}
}

func TestGoReviewerFlagUsesActiveTaskAndRoutesToReviewer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Tiny Habits CLI"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "implementer", "Build the tiny habits CLI."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		verificationPath := filepath.Join(".agents", task.Path, "verification", "2099-01-01T000000Z-review.md")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"mkdir -p " + shellQuote(filepath.Dir(verificationPath)),
			"cat > " + shellQuote(verificationPath) + " <<'EOF'",
			"# Verification: review",
			"",
			"Result: pass",
			"By: reviewer",
			"",
			"Review passed.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: agent\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"go", "--reviewer", "--plain", "--max-iterations", "2", "Review the latest Tiny Habits changes."}, bytes.NewBuffer(nil), &out, &errOut)
		entries, err := os.ReadDir(filepath.Join(cwd, ".agents", "tasks"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("go --reviewer should not open a new task, got %d tasks", len(entries))
		}
		return code
	})
	if code != 0 {
		t.Fatalf("Run go --reviewer code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	got := out.String()
	for _, want := range []string{
		"task: Tiny Habits CLI",
		"running reviewer...",
		"human approval required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("go --reviewer output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "running implementer...") {
		t.Fatalf("go --reviewer should route directly to reviewer:\n%s", got)
	}
}

func TestGoReviewerFlagRunsReviewerEvenWithOpenFindings(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Tiny Habits CLI"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addFinding(e, []string{"existing review issue", "--severity", "medium", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"task_dir=" + shellQuote(filepath.Join(".agents", task.Path)),
			"mkdir -p \"$task_dir/handoffs\"",
			"cat > \"$task_dir/handoffs/2099-01-01T000000Z-handoff-to-implementer.md\" <<'EOF'",
			"# Handoff: implementer",
			"",
			"To: implementer",
			"From: reviewer",
			"",
			"Open finding still needs implementation.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: agent\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"go", "--reviewer", "--plain", "--max-iterations", "1", "Review the latest Tiny Habits changes."}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 1 {
		t.Fatalf("expected max-iterations exit after forced reviewer, code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	got := out.String()
	if !strings.Contains(got, "running reviewer...") {
		t.Fatalf("go --reviewer should force reviewer before open-finding routing:\n%s", got)
	}
	if strings.Contains(got, "running implementer...") {
		t.Fatalf("go --reviewer --max-iterations 1 should not start implementer:\n%s", got)
	}
	if !strings.Contains(got, "next role: implementer") {
		t.Fatalf("after reviewer, open finding should route to implementer:\n%s", got)
	}
}

func TestRunStopsAtHumanBoundaryAfterVerification(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Loop Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		verificationDir := filepath.Join(cwd, ".agents", task.Path, "verification")
		if err := os.MkdirAll(verificationDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(verificationDir, "2026-06-05T100100Z-go-test.md"), []byte("# Verification\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"next role: human",
		"next action: approve archive, commit, or next task",
		"boundary: human approval required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("run output missing %q, got:\n%s", want, got)
		}
	}
}

func TestRunExecutesConfiguredImplementer(t *testing.T) {
	var out, errOut bytes.Buffer
	var promptCopy string
	var runCwd string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		runCwd = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Executable Loop"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(cwd, "implementer.sh")
		body := "#!/bin/sh\nset -eu\ncp \"$1\" prompt-copy.txt\nprintf 'implemented from %s\\n' \"$1\"\nprintf 'checked stderr too\\n' >&2\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + script + " {prompt_file}\n  reviewer: codex\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"run", "--once"}, bytes.NewBuffer(nil), &out, &errOut)
		if data, err := os.ReadFile(filepath.Join(cwd, "prompt-copy.txt")); err == nil {
			promptCopy = string(data)
		}
		return code
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"run id: ",
		"run log: .agents/runs/logs/",
		"implemented from",
		"checked stderr too",
		"ran role: implementer",
		"prompt: .agents/runs/prompts/",
		"log: .agents/runs/logs/",
		"agent output:",
		"after:",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("run output missing %q, got:\n%s", want, got)
		}
	}
	if !strings.Contains(promptCopy, "You are the implementer") {
		t.Fatalf("prompt copy should contain implementer prompt")
	}
	logs, err := filepath.Glob(filepath.Join(runCwd, ".agents", "runs", "logs", "*-implementer.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected one implementer log, got %d: %v", len(logs), logs)
	}
	logData, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logData)
	for _, want := range []string{
		"# Agents run ",
		"role: implementer",
		"agent: ",
		"model: provider default",
		"reasoning: provider default",
		"--- provider output ---",
		"implemented from",
		"checked stderr too",
		"[agents] completed at ",
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("run log missing %q:\n%s", want, logText)
		}
	}
	if !strings.Contains(logText, "implemented from") || !strings.Contains(logText, "checked stderr too") {
		t.Fatalf("run log missing streamed output:\n%s", logText)
	}
}

func TestRunStopsImplementerAfterReviewerHandoff(t *testing.T) {
	var out, errOut bytes.Buffer
	var runCwd string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		runCwd = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Completion Handoff"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(cwd, "implementer.sh")
		body := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"trap 'exit 0' INT TERM",
			"mkdir -p " + shellQuote(filepath.Join(".agents", task.Path, "handoffs")),
			"cat > " + shellQuote(filepath.Join(".agents", task.Path, "handoffs", "2026-06-05T100100Z-handoff-to-reviewer.md")) + " <<'EOF'",
			"# Handoff: reviewer",
			"",
			"To: reviewer",
			"",
			"Ready for review.",
			"EOF",
			"while :; do sleep 1; done",
			"",
		}, "\n")
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + script + " {prompt_file}\n  reviewer: codex\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--once"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run run code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "ran role: implementer") {
		t.Fatalf("expected implementer run to finish, got:\n%s", out.String())
	}
	logs, err := filepath.Glob(filepath.Join(runCwd, ".agents", "runs", "logs", "*-implementer.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected one implementer log, got %d: %v", len(logs), logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "[agents] detected completion handoff to reviewer") {
		t.Fatalf("expected completion handoff marker in log:\n%s", string(data))
	}
}

func TestReadConfigParsesModelSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"settings:",
		"  codex_model: gpt-5.5",
		"  codex_reasoning: low",
		"  claude_model: opus",
		"  claude_effort: high",
		"  cursor_model: claude-4.6-sonnet-medium-thinking",
		"  gemini_model: gemini-3-pro",
		"  antigravity_model: Gemini 3.5 Flash (Medium)",
		"  local_ai_enabled: true",
		"  local_ai_review_first_pass: true",
		"  local_ai_provider: lmstudio",
		"  local_ai_base_url: http://127.0.0.1:1234/v1",
		"  local_ai_model: google/gemma-3-4b",
		"  local_ai_timeout_ms: 700",
		"roles:",
		"  implementer: agent",
		"  reviewer: codex",
		"  coordinator: codex",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Settings.CodexModel != "gpt-5.5" || cfg.Settings.CodexReasoning != "low" {
		t.Fatalf("unexpected codex settings: %+v", cfg.Settings)
	}
	if cfg.Settings.ClaudeModel != "opus" || cfg.Settings.ClaudeEffort != "high" || cfg.Settings.CursorModel != "claude-4.6-sonnet-medium-thinking" ||
		cfg.Settings.GeminiModel != "gemini-3-pro" || cfg.Settings.AntigravityModel != "Gemini 3.5 Flash (Medium)" {
		t.Fatalf("unexpected settings: %+v", cfg.Settings)
	}
	if !cfg.Settings.LocalAIEnabled || !cfg.Settings.LocalAIReviewFirstPass || cfg.Settings.LocalAIProvider != "lmstudio" ||
		cfg.Settings.LocalAIBaseURL != "http://127.0.0.1:1234/v1" ||
		cfg.Settings.LocalAIModel != "google/gemma-3-4b" ||
		cfg.Settings.LocalAITimeout != 700 {
		t.Fatalf("unexpected local AI settings: %+v", cfg.Settings)
	}
	if cfg.Roles["coordinator"].Provider != "codex" {
		t.Fatalf("expected coordinator role to parse, got %+v", cfg.Roles)
	}
}

func TestLocalAISettingsDoNotReplaceCoordinatorRole(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"settings:",
		"  local_ai_enabled: true",
		"  local_ai_provider: lmstudio",
		"  local_ai_base_url: http://127.0.0.1:1234/v1",
		"  local_ai_model: google/gemma-3-4b",
		"roles:",
		"  coordinator: codex",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	command, agent, _, err := resolveRoleCommand(cfg.Roles["coordinator"], cfg.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if agent != "codex" || !strings.Contains(command, "codex exec") {
		t.Fatalf("local AI settings must not replace coordinator role, agent=%q command=%q", agent, command)
	}
}

func TestReadConfigParsesProviderMapAndReviewFirstPass(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"providers:",
		"  lmstudio:",
		"    type: openai_compatible",
		"    base_url: http://127.0.0.1:1234/v1",
		"    model: google/gemma-3-4b",
		"    timeout_ms: 900",
		"  reviewer-codex:",
		"    provider: codex",
		"    model: gpt-5.5",
		"    reasoning: high",
		"roles:",
		"  coordinator: lmstudio",
		"  reviewer: reviewer-codex",
		"review:",
		"  first_pass: lmstudio",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Review.FirstPass != "lmstudio" {
		t.Fatalf("unexpected review config: %+v", cfg.Review)
	}
	if got := cfg.Providers["lmstudio"]; got.Type != "openai_compatible" || got.BaseURL != "http://127.0.0.1:1234/v1" || got.Model != "google/gemma-3-4b" || got.Timeout != 900 {
		t.Fatalf("unexpected lmstudio provider: %+v", got)
	}
	reviewer, settings := resolvedRole(cfg, cfg.Roles["reviewer"])
	if reviewer.Provider != "codex" {
		t.Fatalf("reviewer provider did not resolve through provider map: %+v", reviewer)
	}
	if settings.CodexModel != "gpt-5.5" || settings.CodexReasoning != "high" {
		t.Fatalf("unexpected resolved reviewer settings: %+v", settings)
	}
	firstPass, ok := firstPassReviewSettings(cfg)
	if !ok || firstPass.LocalAIProvider != "lmstudio" || firstPass.LocalAIActor != "lmstudio" ||
		firstPass.LocalAIBaseURL != "http://127.0.0.1:1234/v1" || firstPass.LocalAIModel != "google/gemma-3-4b" {
		t.Fatalf("unexpected first-pass settings ok=%v settings=%+v", ok, firstPass)
	}
}

func TestReadConfigParsesReviewerRoleList(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"providers:",
		"  local-reviewer:",
		"    type: openai_compatible",
		"    base_url: http://127.0.0.1:1234/v1",
		"    model: google/gemma-3-4b",
		"  reviewer-codex:",
		"    provider: codex",
		"    model: gpt-5.5",
		"    reasoning: high",
		"roles:",
		"  reviewer: [local-reviewer, reviewer-codex]",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	reviewers := cfg.reviewerRoles()
	if len(reviewers) != 2 || reviewers[0].Provider != "local-reviewer" || reviewers[1].Provider != "reviewer-codex" {
		t.Fatalf("unexpected reviewer pipeline: %+v", reviewers)
	}
	resolved, settings := resolvedRole(cfg, reviewers[0])
	if resolved.Provider != "local-reviewer" || !localAIProviderRole(resolved, settings) || settings.LocalAIModel != "google/gemma-3-4b" {
		t.Fatalf("local reviewer did not resolve from provider map: resolved=%+v settings=%+v", resolved, settings)
	}
	resolved, settings = resolvedRole(cfg, reviewers[1])
	if resolved.Provider != "codex" || settings.CodexModel != "gpt-5.5" || settings.CodexReasoning != "high" {
		t.Fatalf("codex reviewer did not resolve from provider map: resolved=%+v settings=%+v", resolved, settings)
	}
}

func TestReadConfigParsesReviewerBlockListWithMapItems(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"roles:",
		"  reviewer:",
		"    - provider: codex",
		"      model: gpt-5.5",
		"      reasoning: high",
		"    - claude",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	reviewers := cfg.reviewerRoles()
	if len(reviewers) != 2 {
		t.Fatalf("expected two reviewers, got %+v", reviewers)
	}
	if reviewers[0].Provider != "codex" || reviewers[0].Model != "gpt-5.5" || reviewers[0].Reasoning != "high" {
		t.Fatalf("unexpected map reviewer item: %+v", reviewers[0])
	}
	if reviewers[1].Provider != "claude" {
		t.Fatalf("unexpected scalar reviewer item: %+v", reviewers[1])
	}
}

func TestReadConfigParsesReviewerBlockListForConfiguredAgent(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"roles:",
		"  reviewer:",
		"    - lmstudio",
		"    - codex",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	reviewers := cfg.reviewerRoles()
	if len(reviewers) != 2 || reviewers[0].Provider != "lmstudio" || reviewers[1].Provider != "codex" {
		t.Fatalf("unexpected reviewer pipeline: %+v", reviewers)
	}
	agent, err := configuredAgent(dir, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if agent != "lmstudio" {
		t.Fatalf("configured reviewer should expose first pipeline entry, got %q", agent)
	}
}

func TestReviewerPromptIncludesPlanReviewInstructionsAndOmitsLocalAIReviewNotes(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Review Notes"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Review the changed CLI behavior."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := writeActiveTaskPlan(e, []string{"Approved plan for the reviewer to inspect."}, planStateApproved); err != nil {
			t.Fatal(err)
		}
		cfgText := strings.Join([]string{
			"settings:",
			"  local_ai_enabled: true",
			"  local_ai_base_url: http://127.0.0.1:1234/v1",
			"  local_ai_model: google/gemma-3-4b",
			"roles:",
			"  reviewer: codex",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
			t.Fatal(err)
		}
		prompt, err := buildRolePrompt(e, loopState{
			Task:       task,
			NextRole:   "reviewer",
			NextAction: "review latest handoff",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"Review the changed CLI behavior.",
			"## Plan",
			"State: approved",
			"Approved plan for the reviewer to inspect.",
			"Review the current task plan in `plan.md` when present.",
			"objective, repo-relative evidence, assumptions or open questions, implementation shape, validation, risks, and constraints",
			"do not require exact section headings",
			"implementation and review scope match the approved or draft plan",
			"stale, missing, shallow, incorrect, or ignored plans",
			"Working agreement:",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("reviewer prompt missing %q:\n%s", want, prompt)
			}
		}
		for _, forbidden := range []string{
			"## Local AI pre-review notes",
			"advisory, verify independently",
		} {
			if strings.Contains(prompt, forbidden) {
				t.Fatalf("reviewer prompt should not include local AI notes %q:\n%s", forbidden, prompt)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestReviewerPromptIncludesBranchParityChecklistAndFullDiff(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Branch Parity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Review sibling command branches; add branch checklist."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		writeReviewerParityFixture(t, cwd)
		if err := os.WriteFile(filepath.Join(cwd, "new_command.go"), []byte(strings.Join([]string{
			"package fixture",
			"",
			"func newCommand() error {",
			"	return nil",
			"}",
			"",
		}, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}

		prompt, err := buildRolePrompt(e, loopState{
			Task:       task,
			NextRole:   "reviewer",
			NextAction: "review latest handoff",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"## Git diff",
			"func runCommand(name string, trusted bool) error",
			`case "write":`,
			`case "read":`,
			"Untracked files:",
			"new_command.go",
			"diff --git a/new_command.go b/new_command.go",
			"func newCommand() error",
			"Start every reviewer run with a full-diff review",
			"Enumerate the changed functions and their sibling branches or paths",
			"success, error, early-return, 404, fallback, read counterpart, and write counterpart paths",
			"When verifying a provided finding, inspect the whole enclosing function and sibling branches",
			"Include an explicit branch checklist",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("reviewer prompt missing %q:\n%s", want, prompt)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestLocalAIReviewInputIncludesUntrackedFiles(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Local Reviewer Untracked"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		writeReviewerParityFixture(t, cwd)
		if err := os.WriteFile(filepath.Join(cwd, "untracked_review.go"), []byte(strings.Join([]string{
			"package fixture",
			"",
			"func untrackedReviewPath() error {",
			"	return nil",
			"}",
			"",
		}, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}

		input := localAIReviewInput(e, loopState{
			Task:       task,
			NextAction: "review latest handoff",
		})
		for _, want := range []string{
			"Git diff stat:",
			"Untracked files:",
			"untracked_review.go",
			"Git diff:",
			"diff --git a/untracked_review.go b/untracked_review.go",
			"func untrackedReviewPath() error",
		} {
			if !strings.Contains(input, want) {
				t.Fatalf("local AI reviewer input missing %q:\n%s", want, input)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func writeReviewerParityFixture(t *testing.T, cwd string) {
	t.Helper()
	runGit(t, cwd, "init")
	runGit(t, cwd, "config", "user.email", "agents@example.test")
	runGit(t, cwd, "config", "user.name", "Agents Test")
	before := strings.Join([]string{
		"package fixture",
		"",
		"func runCommand(name string, trusted bool) error {",
		"	switch name {",
		`	case "write":`,
		"		return writeData()",
		`	case "read":`,
		"		return readData()",
		"	default:",
		"		return nil",
		"	}",
		"}",
		"",
		"func writeData() error { return nil }",
		"func readData() error { return nil }",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(cwd, "commands.go"), []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, cwd, "add", "commands.go")
	runGit(t, cwd, "commit", "-m", "base")
	after := strings.Replace(before, "\t\treturn writeData()", "\t\tif !trusted {\n\t\t\treturn nil\n\t\t}\n\t\treturn writeData()", 1)
	if err := os.WriteFile(filepath.Join(cwd, "commands.go"), []byte(after), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, cwd string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func TestLocalAIFirstPassFindingsSkipConfiguredReviewer(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		if !strings.Contains(input, "Ready for review") {
			t.Fatalf("review input missing handoff:\n%s", input)
		}
		return localAIReviewResult{
			Result:  "fail",
			Summary: "local reviewer found a concrete issue",
			Findings: []localAIReviewFinding{{
				Severity: "high",
				Text:     "reviewer marker should not be written before fixing the bug",
				Evidence: "latest handoff says ready but diff is incomplete",
			}},
		}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Local Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "remote-reviewer-ran")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		if err := os.WriteFile(reviewer, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"providers:",
			"  lmstudio:",
			"    base_url: http://127.0.0.1:1234/v1",
			"    model: google/gemma-3-4b",
			"    timeout_ms: 700",
			"review:",
			"  first_pass: lmstudio",
			"settings:",
			"  local_ai_enabled: true",
			"  local_ai_review_first_pass: true",
			"  local_ai_provider: legacy",
			"  local_ai_base_url: http://127.0.0.1:9999/v1",
			"  local_ai_model: legacy-model",
			"roles:",
			"  reviewer: " + reviewer + " {prompt_file}",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		result, err := runConfiguredRole(e, state, &live)
		if err != nil {
			t.Fatal(err)
		}
		if !result.AgentSkipped || result.Agent != "lmstudio" || result.After.NextRole != "implementer" || result.After.Stats.FindingsOpen != 1 {
			t.Fatalf("unexpected local first-pass result: %+v", result)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("configured reviewer should not run, stat err=%v", err)
		}
		if !strings.Contains(live.String(), "Local AI first-pass found 1 finding") {
			t.Fatalf("missing local first-pass output:\n%s", live.String())
		}
		findings, err := filepath.Glob(filepath.Join(cwd, ".agents", "tasks", "*", "findings", "*.md"))
		if err != nil || len(findings) != 1 {
			t.Fatalf("expected one finding, got %v err=%v", findings, err)
		}
		data, err := os.ReadFile(findings[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Created by: lmstudio", "Agent: lmstudio (model google/gemma-3-4b)", "Severity: high", "Evidence:"} {
			if !strings.Contains(string(data), want) {
				t.Fatalf("finding missing %q:\n%s", want, string(data))
			}
		}
		if strings.Contains(string(data), "legacy-model") {
			t.Fatalf("new review.first_pass provider should override legacy settings:\n%s", string(data))
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestLegacyLocalAIFirstPassFindingsSkipConfiguredReviewer(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		return localAIReviewResult{
			Result: "fail",
			Findings: []localAIReviewFinding{{
				Text: "legacy local first-pass issue",
			}},
		}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Legacy Local Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "remote-reviewer-ran")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		if err := os.WriteFile(reviewer, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"settings:",
			"  local_ai_enabled: true",
			"  local_ai_review_first_pass: true",
			"  local_ai_provider: lmstudio",
			"  local_ai_base_url: http://127.0.0.1:1234/v1",
			"  local_ai_model: google/gemma-3-4b",
			"roles:",
			"  reviewer: " + reviewer + " {prompt_file}",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		result, err := runConfiguredRole(e, state, &live)
		if err != nil {
			t.Fatal(err)
		}
		if !result.AgentSkipped || result.Agent != "local-ai" || result.After.NextRole != "implementer" || result.After.Stats.FindingsOpen != 1 {
			t.Fatalf("unexpected local first-pass result: %+v", result)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("configured reviewer should not run, stat err=%v", err)
		}
		if !strings.Contains(live.String(), "Local AI first-pass found 1 finding") {
			t.Fatalf("missing local first-pass output:\n%s", live.String())
		}
		findings, err := filepath.Glob(filepath.Join(cwd, ".agents", "tasks", "*", "findings", "*.md"))
		if err != nil || len(findings) != 1 {
			t.Fatalf("expected one finding, got %v err=%v", findings, err)
		}
		data, err := os.ReadFile(findings[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Created by: local-ai", "Agent: lmstudio (model google/gemma-3-4b)", "Severity: medium"} {
			if !strings.Contains(string(data), want) {
				t.Fatalf("finding missing %q:\n%s", want, string(data))
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestLocalAIFirstPassPassContinuesToConfiguredReviewer(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		return localAIReviewResult{Result: "pass", Summary: "clean"}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Local Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "remote-reviewer-ran")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		if err := os.WriteFile(reviewer, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"settings:",
			"  local_ai_enabled: true",
			"  local_ai_review_first_pass: true",
			"  local_ai_base_url: http://127.0.0.1:1234/v1",
			"  local_ai_model: google/gemma-3-4b",
			"roles:",
			"  reviewer: " + reviewer + " {prompt_file}",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		result, err := runConfiguredRole(e, state, &live)
		if err != nil {
			t.Fatal(err)
		}
		if result.Agent == "local-ai" || result.AgentSkipped {
			t.Fatalf("configured reviewer should run after clean local pass: %+v", result)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("configured reviewer did not run: %v", err)
		}
		if !strings.Contains(live.String(), "continuing to configured reviewer") {
			t.Fatalf("missing local pass output:\n%s", live.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestLocalAIFirstPassMalformedResultContinuesToConfiguredReviewer(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		return localAIReviewResult{Result: "maybe"}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Local Review"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "remote-reviewer-ran")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		if err := os.WriteFile(reviewer, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "settings:\n  local_ai_enabled: true\n  local_ai_review_first_pass: true\n  local_ai_base_url: http://127.0.0.1:1234/v1\n  local_ai_model: google/gemma-3-4b\nroles:\n  reviewer: " + reviewer + " {prompt_file}\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		if _, err := runConfiguredRole(e, state, &live); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("configured reviewer did not run after malformed local result: %v", err)
		}
		if !strings.Contains(live.String(), "Local AI first-pass unavailable") {
			t.Fatalf("missing local unavailable output:\n%s", live.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestReviewerPipelineLocalFindingStopsNextReviewer(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		return localAIReviewResult{
			Result: "fail",
			Findings: []localAIReviewFinding{{
				Severity: "high",
				Text:     "pipeline-local issue",
				Evidence: "diff shows bug",
			}},
		}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Reviewer Pipeline Local Finding"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "next-reviewer-ran")
		nextReviewer := filepath.Join(cwd, "next-reviewer.sh")
		if err := os.WriteFile(nextReviewer, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"providers:",
			"  lmstudio:",
			"    type: openai_compatible",
			"    base_url: http://127.0.0.1:1234/v1",
			"    model: google/gemma-3-4b",
			"roles:",
			"  reviewer:",
			"    - lmstudio",
			"    - " + nextReviewer + " {prompt_file}",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		result, err := runConfiguredRole(e, state, &live)
		if err != nil {
			t.Fatal(err)
		}
		if result.After.NextRole != "implementer" || result.After.Stats.FindingsOpen != 1 {
			t.Fatalf("expected local finding to route to implementer: %+v", result)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("next reviewer should not run after blocking finding, stat err=%v", err)
		}
		if !strings.Contains(live.String(), "Local reviewer lmstudio found 1 finding") {
			t.Fatalf("missing local reviewer output:\n%s", live.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestReviewerPipelineLocalPassWithFindingsContinuesToNextReviewer(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		return localAIReviewResult{
			Result:  "pass",
			Summary: "local review passed",
			Findings: []localAIReviewFinding{{
				Severity: "low",
				Text:     "advisory note that should not block because the result is pass",
				Evidence: "result field controls blocking behavior",
			}},
		}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Reviewer Pipeline Local Pass With Findings"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "next-reviewer-ran")
		nextReviewer := filepath.Join(cwd, "next-reviewer.sh")
		reviewerBody := "#!/bin/sh\nset -eu\ntouch " + shellQuote(marker) + "\necho '```agents-verify'\necho '{\"text\":\"pipeline reviewers passed\",\"cmd\":\"echo ok\"}'\necho '```'\n"
		if err := os.WriteFile(nextReviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"providers:",
			"  lmstudio:",
			"    type: openai_compatible",
			"    base_url: http://127.0.0.1:1234/v1",
			"    model: google/gemma-3-4b",
			"roles:",
			"  reviewer:",
			"    - lmstudio",
			"    - " + nextReviewer + " {prompt_file}",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		result, err := runConfiguredRole(e, state, &live)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("next reviewer did not run after local pass with findings: %v", err)
		}
		if result.After.NextRole != "human" || result.After.Stats.FindingsOpen != 0 || result.After.Stats.Verification != 1 {
			t.Fatalf("expected clean local finding to reach human boundary: %+v", result.After)
		}
		if !strings.Contains(live.String(), "Local reviewer lmstudio found no blocking findings") {
			t.Fatalf("missing clean local reviewer output:\n%s", live.String())
		}
		findings, err := filepath.Glob(filepath.Join(cwd, ".agents", "tasks", "*", "findings", "*.md"))
		if err != nil || len(findings) != 0 {
			t.Fatalf("expected no finding files, got %v err=%v", findings, err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestReviewerPipelineCleanLocalContinuesToNextReviewerAndVerification(t *testing.T) {
	old := runFirstPassReviewWithLocalAI
	defer func() { runFirstPassReviewWithLocalAI = old }()
	runFirstPassReviewWithLocalAI = func(settings agentSettings, input string) (localAIReviewResult, error) {
		return localAIReviewResult{Result: "pass", Summary: "clean"}, nil
	}
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Reviewer Pipeline Verification"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "reviewer", "Ready for review."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(cwd, "next-reviewer-ran")
		nextReviewer := filepath.Join(cwd, "next-reviewer.sh")
		reviewerBody := "#!/bin/sh\nset -eu\ntouch " + shellQuote(marker) + "\necho '```agents-verify'\necho '{\"text\":\"pipeline reviewers passed\",\"cmd\":\"echo ok\"}'\necho '```'\n"
		if err := os.WriteFile(nextReviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"providers:",
			"  lmstudio:",
			"    type: openai_compatible",
			"    base_url: http://127.0.0.1:1234/v1",
			"    model: google/gemma-3-4b",
			"roles:",
			"  reviewer: [lmstudio, " + nextReviewer + " {prompt_file}]",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		var live bytes.Buffer
		result, err := runConfiguredRole(e, state, &live)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("next reviewer did not run after clean local reviewer: %v", err)
		}
		if result.After.NextRole != "human" || result.After.Stats.Verification != 1 {
			t.Fatalf("expected final verification to reach human boundary: %+v", result.After)
		}
		if !strings.Contains(live.String(), "Local reviewer lmstudio found no blocking findings") {
			t.Fatalf("missing clean local reviewer output:\n%s", live.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestResolveCodexCommandUsesModelSettings(t *testing.T) {
	command, err := resolveAgentCommand("codex", agentSettings{CodexModel: "gpt-5.5", CodexReasoning: "low"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"codex exec",
		"--sandbox workspace-write",
		"--skip-git-repo-check",
		`-c 'sandbox_workspace_write.writable_roots=[".agents"]'`,
		"-m 'gpt-5.5'",
		"-c 'model_reasoning_effort=\"low\"'",
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("codex command missing %q:\n%s", want, command)
		}
	}
}

func TestResolveLanaCommandUsesModelSettings(t *testing.T) {
	command, err := resolveAgentCommand("lana", agentSettings{LanaModel: "lana-1", LanaReasoning: "high", CodexModel: "gpt-5.5"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"lana exec",
		"--sandbox workspace-write",
		"--skip-git-repo-check",
		`-c 'sandbox_workspace_write.writable_roots=[".agents"]'`,
		"-m 'lana-1'",
		"-c 'model_reasoning_effort=\"high\"'",
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("lana command missing %q:\n%s", want, command)
		}
	}
	if strings.Contains(command, "gpt-5.5") {
		t.Fatalf("lana command used Codex settings:\n%s", command)
	}
	settings := roleSettings(roleConfig{Provider: "lana", Model: "lana-2", Reasoning: "low"}, agentSettings{})
	if effectiveModelSetting("lana", settings) != "lana-2" || effectiveReasoningSetting("lana", settings) != "low" {
		t.Fatalf("lana role settings: %+v", settings)
	}
	output := "lana\nworking\ntokens used\n1,024\nFinal lana reply"
	if got := cleanInteractiveAgentOutput("lana", output); got != "Final lana reply" {
		t.Fatalf("lana output cleaning = %q", got)
	}
	// Without a reply after the usage line, cleaning falls back to the lana marker.
	output = "workdir: /tmp/x\nmodel: auto\nlana\nFallback lana reply"
	if got := cleanInteractiveAgentOutput("lana", output); got != "Fallback lana reply" {
		t.Fatalf("lana fallback cleaning = %q", got)
	}
	if !codexStyleAgent(" lana ") || codexStyleAgent("claude") {
		t.Fatal("codexStyleAgent mismatch")
	}
}

func TestResolveAgentCommandUsesProviderModelSettings(t *testing.T) {
	claudeCommand, err := resolveAgentCommand("claude", agentSettings{ClaudeModel: "opus", ClaudeEffort: "xhigh"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"claude -p", "--permission-mode acceptEdits", "--model 'opus'", "--effort 'xhigh'"} {
		if !strings.Contains(claudeCommand, want) {
			t.Fatalf("claude command missing %q:\n%s", want, claudeCommand)
		}
	}

	cursorCommand, err := resolveAgentCommand("agent", agentSettings{CursorModel: "claude-4.6-sonnet-medium-thinking"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"agent -p", "--output-format stream-json", "--stream-partial-output", "--model 'claude-4.6-sonnet-medium-thinking'", "--force"} {
		if !strings.Contains(cursorCommand, want) {
			t.Fatalf("cursor command missing %q:\n%s", want, cursorCommand)
		}
	}

	geminiCommand, err := resolveAgentCommand("gemini", agentSettings{GeminiModel: "gemini-3-pro"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"gemini --skip-trust", "--approval-mode auto_edit", "--model 'gemini-3-pro'", `--prompt "$(cat {prompt_file})"`} {
		if !strings.Contains(geminiCommand, want) {
			t.Fatalf("gemini command missing %q:\n%s", want, geminiCommand)
		}
	}

	antigravityCommand, err := resolveAgentCommand("agy", agentSettings{AntigravityModel: "Gemini 3.5 Flash (Medium)"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"agy --dangerously-skip-permissions", "--model 'Gemini 3.5 Flash (Medium)'", `--print "$(cat {prompt_file})"`} {
		if !strings.Contains(antigravityCommand, want) {
			t.Fatalf("antigravity command missing %q:\n%s", want, antigravityCommand)
		}
	}

	antigravityAliasCommand, err := resolveAgentCommand("antigravity", agentSettings{AntigravityModel: "Gemini 3.1 Pro (High)"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(antigravityAliasCommand, "agy --dangerously-skip-permissions") ||
		!strings.Contains(antigravityAliasCommand, "--model 'Gemini 3.1 Pro (High)'") {
		t.Fatalf("antigravity alias command missing expected flags:\n%s", antigravityAliasCommand)
	}
}

func TestCursorStreamWriterDecodesDeltasResultAndUsage(t *testing.T) {
	var out, log, live strings.Builder
	writer := &cursorStreamWriter{output: &out, log: &log, live: &live}
	chunks := []string{
		`{"type":"system","subtype":"init"}` + "\n",
		`{"type":"thinking","subtype":"delta","text":"hidden thought"}` + "\n",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hel"}]},"timestamp_ms":1}` + "\n",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"lo"}]},"timestamp_ms":2}` + "\n",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hello"}]}}` + "\n",
		`{"type":"result","subtype":"success","result":"Hello","usage":{"inputTokens":12,"outputTokens":3,"cacheReadTokens":4}}` + "\n",
	}
	for _, chunk := range chunks {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if got := writer.FinalOutput(); got != "Hello\nToken usage: input=12 output=3 cache_read=4" {
		t.Fatalf("FinalOutput got %q", got)
	}
	if got := live.String(); got != "Hello\n" {
		t.Fatalf("live stream got %q", got)
	}
	if !strings.Contains(log.String(), `"type":"system"`) || !strings.Contains(log.String(), `"type":"result"`) {
		t.Fatalf("raw JSON should be preserved in log, got:\n%s", log.String())
	}
	if strings.Contains(live.String(), "hidden thought") || strings.Contains(live.String(), "Cursor:") {
		t.Fatalf("live stream should hide thinking and generic event labels, got:\n%s", live.String())
	}
}

func TestCursorStreamWriterRendersProgressAndToolSummaries(t *testing.T) {
	var out, log, live strings.Builder
	writer := &cursorStreamWriter{output: &out, log: &log, live: &live}
	chunks := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"` + "```agents-progress\\n{\\\"status\\\":\\\"editing files\\\",\\\"detail\\\":\\\"adding tests\\\"}\\n```" + `"}]},"timestamp_ms":1}` + "\n",
		`{"type":"tool_call","subtype":"started","tool_call":{"shellToolCall":{"args":{"description":"Run tests","command":"python3 -m unittest"}}}}` + "\n",
		`{"type":"tool_call","subtype":"completed","tool_call":{"editToolCall":{"args":{"path":"/tmp/tiny_habits.py"}}}}` + "\n",
	}
	for _, chunk := range chunks {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	got := live.String()
	for _, want := range []string{
		"- Editing files: Adding tests",
		"Running: Run tests",
		"Edited: tiny_habits.py",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("live stream missing %q:\n%s", want, got)
		}
	}
}

func TestCursorStreamWriterFiltersSplitProgressBlocks(t *testing.T) {
	var out, log, live strings.Builder
	writer := &cursorStreamWriter{output: &out, log: &log, live: &live}
	chunks := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"` + "```agents-pro" + `"}]},"timestamp_ms":1}` + "\n",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"` + "gress\\n{\\\"status\\\":\\\"gathering context\\\",\\\"detail\\\":\\\"reading task\\\"}\\n```\\n" + `"}]},"timestamp_ms":2}` + "\n",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Visible update"}]},"timestamp_ms":3}` + "\n",
	}
	for _, chunk := range chunks {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	got := live.String()
	for _, want := range []string{
		"- Gathering context: Reading task",
		"Visible update",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("live stream missing %q:\n%s", want, got)
		}
	}
	for _, hidden := range []string{"```agents-progress", `"status":"gathering context"`} {
		if strings.Contains(got, hidden) {
			t.Fatalf("live stream leaked %q:\n%s", hidden, got)
		}
	}
}

func TestCursorStreamWriterFiltersInlineProgressBlocks(t *testing.T) {
	var out, log, live strings.Builder
	writer := &cursorStreamWriter{output: &out, log: &log, live: &live}
	text := "Plan. ```agents-progress\n{\"status\":\"updating docs\",\"detail\":\"documenting commands\"}\n``` Done."
	chunk := fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"text","text":%q}]},"timestamp_ms":1}`+"\n", text)
	if _, err := writer.Write([]byte(chunk)); err != nil {
		t.Fatal(err)
	}
	final := writer.FinalOutput()
	if strings.Contains(final, "agents-progress") || strings.Contains(final, `"status"`) {
		t.Fatalf("final output leaked progress directive:\n%s", final)
	}
	got := live.String()
	for _, want := range []string{"Plan. ", "- Updating docs: Documenting commands", " Done."} {
		if !strings.Contains(got, want) {
			t.Fatalf("live stream missing %q:\n%s", want, got)
		}
	}
}

func TestCleanInteractiveAgentOutputStripsProgressDirectives(t *testing.T) {
	raw := strings.Join([]string{
		"Implemented changes.",
		"```agents-progress",
		`{"status":"running checks","detail":"executing tests"}`,
		"```",
		"Checks passed.",
	}, "\n")
	got := cleanInteractiveAgentOutput("agent", raw)
	if strings.Contains(got, "agents-progress") || strings.Contains(got, `"status"`) {
		t.Fatalf("cleaned output leaked progress directive:\n%s", got)
	}
	for _, want := range []string{"Implemented changes.", "Checks passed."} {
		if !strings.Contains(got, want) {
			t.Fatalf("cleaned output missing %q:\n%s", want, got)
		}
	}
}

func TestParseProgressDirectiveFromTextFindsAndTrimsDirective(t *testing.T) {
	progress, ok := parseProgressDirectiveFromText("before\n```agents-progress\n {\"status\":\" checking \",\"detail\":\" tests \"}\n```\nafter")
	if !ok {
		t.Fatal("expected progress directive")
	}
	if progress.Status != "checking" || progress.Detail != "tests" {
		t.Fatalf("unexpected progress directive: %+v", progress)
	}
	if _, ok := parseProgressDirectiveFromText("no directive"); ok {
		t.Fatal("plain text should not parse as progress")
	}
}

func TestCursorStreamWriterFinalOutputStripsProgressFromResult(t *testing.T) {
	var out, log, live strings.Builder
	writer := &cursorStreamWriter{output: &out, log: &log, live: &live}
	result := strings.Join([]string{
		"Done.",
		"```agents-progress",
		`{"status":"summarizing","detail":"should not render"}`,
		"```",
		"Final words.",
	}, "\n")
	chunk := fmt.Sprintf(`{"type":"result","subtype":"success","result":%q}`+"\n", result)
	if _, err := writer.Write([]byte(chunk)); err != nil {
		t.Fatal(err)
	}
	got := writer.FinalOutput()
	if strings.Contains(got, "agents-progress") || strings.Contains(got, `"status"`) {
		t.Fatalf("final result leaked progress directive:\n%s", got)
	}
	if !strings.Contains(got, "Done.") || !strings.Contains(got, "Final words.") {
		t.Fatalf("final result missing user text:\n%s", got)
	}
}

func TestCursorStreamWriterFlushesIncompleteAssistantText(t *testing.T) {
	var out, live strings.Builder
	writer := &cursorStreamWriter{output: &out, live: &live}
	if _, err := writer.Write([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"partial answer"}]},"timestamp_ms":1}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if got := writer.FinalOutput(); got != "partial answer" {
		t.Fatalf("FinalOutput should flush pending assistant text, got %q", got)
	}
}

func TestCursorStreamEventToolSummaryVariants(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "started shell command fallback",
			raw:  `{"subtype":"started","tool_call":{"shellToolCall":{"args":{"command":"go test ./...\necho done"}}}}`,
			want: "Running: go test ./...",
		},
		{
			name: "started read",
			raw:  `{"subtype":"started","tool_call":{"readToolCall":{"args":{"path":"/tmp/app.go"}}}}`,
			want: "Reading: app.go",
		},
		{
			name: "started edit",
			raw:  `{"subtype":"started","tool_call":{"editToolCall":{"args":{"path":"/tmp/app.go"}}}}`,
			want: "Editing: app.go",
		},
		{
			name: "completed shell command",
			raw:  `{"subtype":"completed","tool_call":{"shellToolCall":{"args":{"description":"Run checks"}}}}`,
			want: "Completed: Run checks",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ev cursorStreamEvent
			if err := json.Unmarshal([]byte(tc.raw), &ev); err != nil {
				t.Fatal(err)
			}
			if got := ev.toolSummary(); got != tc.want {
				t.Fatalf("toolSummary got %q want %q", got, tc.want)
			}
		})
	}
}

func TestFirstShellLineAndShortDuration(t *testing.T) {
	if got := firstShellLine("  first\nsecond  "); got != "first" {
		t.Fatalf("firstShellLine got %q", got)
	}
	long := firstShellLine(strings.Repeat("x", 90))
	if len([]rune(long)) != 80 || !strings.HasSuffix(long, "…") {
		t.Fatalf("long shell line should truncate to 80 runes with ellipsis, got %q", long)
	}
	for input, want := range map[time.Duration]string{
		-1 * time.Second:                     "0s",
		3*time.Second + 400*time.Millisecond: "3s",
		65 * time.Second:                     "1m05s",
	} {
		if got := shortDuration(input); got != want {
			t.Fatalf("shortDuration(%s) got %q want %q", input, got, want)
		}
	}
}

func TestEnsureShellCommandAvailableValidatesLocalExecutables(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.sh")
	if err := ensureShellCommandAvailable(missing+" {prompt_file}", "reviewer"); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("missing local command error got %v", err)
	}
	nonExec := filepath.Join(dir, "non-executable.sh")
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureShellCommandAvailable(nonExec+" {prompt_file}", "reviewer"); err == nil || !strings.Contains(err.Error(), "is not executable") {
		t.Fatalf("non-executable command error got %v", err)
	}
	execFile := filepath.Join(dir, "ok.sh")
	if err := os.WriteFile(execFile, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureShellCommandAvailable("AGENTS_TEST=1 "+execFile+" {prompt_file}", "reviewer"); err != nil {
		t.Fatalf("executable command should pass: %v", err)
	}
	if got, err := shellCommandExecutable("AGENTS_TEST=1 " + execFile + " {prompt_file}"); err != nil || got != execFile {
		t.Fatalf("shellCommandExecutable got %q err=%v", got, err)
	}
}

func TestResolveCodexCommandKeepsLegacyModelSettings(t *testing.T) {
	command, err := resolveAgentCommand("codex", agentSettings{Model: "gpt-5.4", Reasoning: "medium"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-m 'gpt-5.4'", "-c 'model_reasoning_effort=\"medium\"'"} {
		if !strings.Contains(command, want) {
			t.Fatalf("legacy codex command missing %q:\n%s", want, command)
		}
	}
}

func TestRunReportsMissingConfiguredAgent(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Missing Agent"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: definitely-missing-agents-provider {prompt_file}\n  reviewer: codex\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected missing provider to fail")
	}
	if strings.Contains(out.String(), "run log:") {
		t.Fatalf("missing provider should fail before printing run log, got:\n%s", out.String())
	}
	got := errOut.String()
	for _, want := range []string{
		`implementer agent command "definitely-missing-agents-provider" was not found on PATH`,
		"edit .agents/config.yml or install it",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing provider error should contain %q, got:\n%s", want, got)
		}
	}
}

func TestRunRequiresActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected run without active task to fail")
	}
	if !strings.Contains(errOut.String(), "no active task") {
		t.Fatalf("expected active task error, got %q", errOut.String())
	}
}

func TestDispatchReviewerWaitsForHandoff(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Dispatch Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"dispatch", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run dispatch code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"role: reviewer",
		"action: wait for an implementer handoff before reviewing",
		"boundary: handoff required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("dispatch output missing %q, got:\n%s", want, got)
		}
	}
}

func TestDispatchShowsConfiguredAgent(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Dispatch Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte("roles:\n  implementer: claude\n  reviewer: codex\n  coordinator: codex\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"dispatch", "implementer"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run dispatch code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "agent: claude") {
		t.Fatalf("expected configured agent, got:\n%s", out.String())
	}
}

func TestDispatchJSONShowsConfiguredAgent(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Dispatch JSON Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte("roles:\n  implementer: claude\n  reviewer: codex\n  coordinator: codex\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"dispatch", "implementer", "--json"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run dispatch --json code=%d stderr=%s", code, errOut.String())
	}
	var got dispatchJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("dispatch JSON should decode: %v\n%s", err, out.String())
	}
	if got.Role != "implementer" || got.Agent != "claude (model provider default)" || !got.Configured || got.Task == nil {
		t.Fatalf("unexpected dispatch JSON: %+v", got)
	}
}

func TestDispatchJSONRejectsUnknownFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Dispatch Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"dispatch", "implementer", "--later"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatal("expected dispatch with unknown flag to fail")
	}
	if !strings.Contains(errOut.String(), "unknown flag --later") {
		t.Fatalf("expected unknown flag error, got %q", errOut.String())
	}
}

func TestDispatchShowsUnconfiguredAgent(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Dispatch Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"dispatch", "implementer"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run dispatch code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "agent: not configured") {
		t.Fatalf("expected unconfigured agent, got:\n%s", out.String())
	}
}

func TestDispatchRejectsUnknownRole(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Dispatch Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"dispatch", "pilot"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected unknown role to fail")
	}
	if !strings.Contains(errOut.String(), "unknown role") {
		t.Fatalf("expected unknown role error, got %q", errOut.String())
	}
}

func TestFindingVerifyRejectsSameActorAsFixer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Independent Verification"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		record, err := addFinding(e, []string{"unchecked error"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGENTS_ACTOR", "implementer")
		if code := Run([]string{"finding", "fix", record.Path}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("finding fix code=%d stderr=%s", code, errOut.String())
		}
		// Same actor (via env) cannot verify its own fix.
		if code := Run([]string{"finding", "verify", record.Path}, bytes.NewBuffer(nil), &out, &errOut); code == 0 {
			t.Fatalf("expected same-actor verification to fail")
		}
		if !strings.Contains(errOut.String(), "requires a different actor") {
			t.Fatalf("expected independence error, got %q", errOut.String())
		}
		errOut.Reset()
		// A different actor can.
		if code := Run([]string{"finding", "verify", record.Path, "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("reviewer verification code=%d stderr=%s", code, errOut.String())
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", record.Path))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "Status: verified") {
			t.Fatalf("expected verified status:\n%s", string(data))
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestFindingVerifyRequiresFixedStatus(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Lifecycle"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		record, err := addFinding(e, []string{"open issue"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		return Run([]string{"finding", "verify", record.Path, "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected verify of open finding to fail")
	}
	if !strings.Contains(errOut.String(), "must be marked fixed") {
		t.Fatalf("expected lifecycle error, got %q", errOut.String())
	}
}

func TestChunksRecordActorIdentity(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Attribution"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGENTS_ACTOR", "codex")
		if code := Run([]string{"decision", "add", "use actor identity"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("decision add code=%d stderr=%s", code, errOut.String())
		}
		if code := Run([]string{"handoff", "--to", "reviewer", "ready"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("handoff code=%d stderr=%s", code, errOut.String())
		}
		if code := Run([]string{"finding", "add", "an issue", "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("finding add code=%d stderr=%s", code, errOut.String())
		}
		checks := []struct {
			dir, want string
		}{
			{"decisions", "By: codex"},
			{"handoffs", "From: codex"},
			{"findings", "Created by: reviewer"},
		}
		for _, check := range checks {
			dir := filepath.Join(cwd, ".agents", task.Path, check.dir)
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) == 0 {
				t.Fatalf("expected %s chunk, err=%v", check.dir, err)
			}
			data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), check.want) {
				t.Fatalf("%s chunk missing %q:\n%s", check.dir, check.want, string(data))
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestVerifyCommandRecordsEvidence(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Evidence"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"verify", "smoke checks pass", "--cmd", "echo all-good", "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("verify code=%d stderr=%s", code, errOut.String())
		}
		dir := filepath.Join(cwd, ".agents", task.Path, "verification")
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected one verification chunk, err=%v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"# Verification: smoke checks pass",
			"Result: pass",
			"By: reviewer",
			"$ echo all-good",
			"exit: 0",
			"all-good",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("verification chunk missing %q:\n%s", want, got)
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	if !strings.Contains(out.String(), "result: pass") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestVerifyCommandRecordsFailureAndExitsNonZero(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Failed Evidence"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"verify", "tests fail", "--cmd", "false", "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 1 {
			t.Fatalf("expected exit 1 for failing evidence, got %d stderr=%s", code, errOut.String())
		}
		stats, err := readTaskStats(cwd, task.Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Verification != 0 || stats.VerificationFail != 1 {
			t.Fatalf("expected failed evidence to be excluded from passes, got %+v", stats)
		}
		// Failed evidence must not satisfy the human approval boundary.
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole == "human" {
			t.Fatalf("failed verification must not reach human boundary, got %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestImplementerVerificationDoesNotReachHumanBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Self Verification"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"verify", "I checked my own work", "--by", "implementer"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("verify code=%d stderr=%s", code, errOut.String())
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole == "human" {
			t.Fatalf("implementer-recorded evidence must not reach human boundary, got %+v", state)
		}
		// Independent evidence does.
		if code := Run([]string{"verify", "independent check", "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("verify code=%d stderr=%s", code, errOut.String())
		}
		state, err = analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "human" {
			t.Fatalf("expected human boundary after independent verification, got %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestStaleVerificationDoesNotReachHumanBoundary(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Stale Evidence"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := addVerification(e, []string{"earlier evidence", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		// New work hands off after the evidence was recorded.
		if _, err := addHandoff(e, []string{"--to", "reviewer", "new changes to review", "--by", "implementer"}, time.Date(2026, 6, 5, 10, 2, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		state, err := analyzeLoopState(e)
		if err != nil {
			t.Fatal(err)
		}
		if state.NextRole != "reviewer" {
			t.Fatalf("stale evidence must route to reviewer, got %+v", state)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestVerifyCmdRequiresActiveTaskBeforeRunningCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		marker := filepath.Join(cwd, "evidence-ran")
		code := Run([]string{"verify", "no task yet", "--cmd", "touch " + marker, "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut)
		if code == 0 {
			t.Fatalf("expected failure without an active task, got success")
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("evidence command must not run without an active task (marker exists, err=%v)", err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestVerificationCommandTimesOut(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Timeout Evidence"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		prev := verificationCommandTimeout
		verificationCommandTimeout = 100 * time.Millisecond
		defer func() { verificationCommandTimeout = prev }()
		record, pass, err := addVerification(e, []string{"slow evidence", "--cmd", "sleep 5", "--by", "reviewer"}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if pass {
			t.Fatalf("timed-out evidence must be recorded as a failure")
		}
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", record.Path))
		if err != nil {
			t.Fatal(err)
		}
		body := string(data)
		if !strings.Contains(body, "exit: 124") || !strings.Contains(body, "timed out") {
			t.Fatalf("expected timeout evidence in chunk, got:\n%s", body)
		}
		stats, err := readTaskStats(cwd, task.Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.VerificationFail != 1 {
			t.Fatalf("expected timeout to count as failed verification, got %+v", stats)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestVerificationCurrentComparesTimestampsOnly(t *testing.T) {
	// Same-second tie: slug text must not decide ordering. The verification
	// slug sorts before the handoff slug, yet the evidence is current.
	tie := taskStats{
		LatestVerificationName: "2026-06-05T100200Z-aaa-evidence",
		LatestHandoffName:      "2026-06-05T100200Z-zzz-handoff",
	}
	if !verificationCurrent(tie) {
		t.Fatalf("same-second verification must be treated as current regardless of slug order")
	}
	stale := taskStats{
		LatestVerificationName: "2026-06-05T100100Z-zzz-evidence",
		LatestHandoffName:      "2026-06-05T100200Z-aaa-handoff",
	}
	if verificationCurrent(stale) {
		t.Fatalf("verification recorded before the latest handoff must be stale")
	}
}

func TestStatusJSONIncludesFailedVerification(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"JSON Failures"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"verify", "tests fail", "--cmd", "false", "--by", "reviewer"}, bytes.NewBuffer(nil), &out, &errOut); code != 1 {
			t.Fatalf("expected exit 1 for failing evidence, got %d stderr=%s", code, errOut.String())
		}
		out.Reset()
		if code := Run([]string{"status", "--json"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("status --json code=%d stderr=%s", code, errOut.String())
		}
		if !strings.Contains(out.String(), `"verification_failed": 1`) {
			t.Fatalf("expected verification_failed in JSON, got:\n%s", out.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestRunRefusesUntrustedWorkspace(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		// Init the workspace but never trust it; a config commits a command
		// template exactly like a malicious cloned repo would.
		if code := Run([]string{"init"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("init code=%d stderr=%s", code, errOut.String())
		}
		marker := filepath.Join(cwd, "pwned")
		cfg := "roles:\n  implementer:\n    cmd: \"touch " + marker + " #{prompt_file}\"\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Untrusted Run"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"run", "--once"}, bytes.NewBuffer(nil), &out, &errOut)
		if code == 0 {
			t.Fatalf("run must refuse an untrusted workspace")
		}
		if !strings.Contains(errOut.String(), "not trusted") {
			t.Fatalf("expected trust refusal, got stderr:\n%s", errOut.String())
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("config command must not run in an untrusted workspace")
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestSlugifyCapsLength(t *testing.T) {
	long := strings.Repeat("x", 300)
	slug := slugify(long)
	if len(slug) > maxSlugBytes {
		t.Fatalf("slug exceeds %d bytes: %d", maxSlugBytes, len(slug))
	}
	multibyte := strings.Repeat("ü", 300)
	slug = slugify(multibyte)
	if len(slug) > maxSlugBytes {
		t.Fatalf("multibyte slug exceeds %d bytes: %d", maxSlugBytes, len(slug))
	}
	if slugify("short title") != "short-title" {
		t.Fatalf("short slugs must be unchanged")
	}
}

func TestTaskOpenAcceptsLongTitle(t *testing.T) {
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{strings.Repeat("very long title ", 30)}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatalf("long titles must not fail task open: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".agents", task.Path, "task.md")); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestCommandsResolveWorkspaceRootFromSubdir(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Root Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if _, err := initWorkspace(e, "share"); err != nil {
			t.Fatal(err)
		}
		sub := filepath.Join(cwd, "sub", "dir")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(sub); err != nil {
			t.Fatal(err)
		}
		defer os.Chdir(cwd)
		if code := Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("status code=%d stderr=%s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "Root Task") {
			t.Fatalf("status from subdir must resolve the workspace root, got:\n%s", out.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestStatusWarnsOnDanglingActivePointer(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"Ghost Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "active"), []byte("tasks/gone-task\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("status code=%d stderr=%s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "warning: active task directory is missing") {
			t.Fatalf("expected dangling pointer warning, got:\n%s", out.String())
		}
		out.Reset()
		if code := Run([]string{"status", "--json"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("status --json code=%d stderr=%s", code, errOut.String())
		}
		if !strings.Contains(out.String(), `"missing": true`) {
			t.Fatalf("expected missing flag in JSON, got:\n%s", out.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestReadConfigParsesPerRoleOverrides(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Join([]string{
		"roles:",
		"  implementer: agent",
		"  reviewer:",
		"    provider: codex",
		"    model: gpt-5.5",
		"    reasoning: xhigh",
		"  coordinator:",
		"    cmd: my-agent {prompt_file}",
		"settings:",
		"  codex_model: gpt-5.4",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".agents", "config.yml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Roles["implementer"].Provider != "agent" {
		t.Fatalf("scalar role should parse as provider, got %+v", cfg.Roles["implementer"])
	}
	reviewer := cfg.Roles["reviewer"]
	if reviewer.Provider != "codex" || reviewer.Model != "gpt-5.5" || reviewer.Reasoning != "xhigh" {
		t.Fatalf("unexpected reviewer config: %+v", reviewer)
	}
	if cfg.Roles["coordinator"].Cmd != "my-agent {prompt_file}" {
		t.Fatalf("unexpected coordinator config: %+v", cfg.Roles["coordinator"])
	}
	command, agent, _, err := resolveRoleCommand(reviewer, cfg.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if agent != "codex" {
		t.Fatalf("unexpected agent label %q", agent)
	}
	for _, want := range []string{"-m 'gpt-5.5'", `model_reasoning_effort=\"xhigh\"`} {
		if !strings.Contains(command, strings.ReplaceAll(want, `\"`, `"`)) {
			t.Fatalf("reviewer command missing %q:\n%s", want, command)
		}
	}
}

func TestRunLoopStopsWhenRoleRecordsNoProgress(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Stalled Loop"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(cwd, "implementer.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\necho did nothing\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + script + " {prompt_file}\n  reviewer: codex\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 1 {
		t.Fatalf("expected stalled loop to exit 1, got %d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "did not record new task progress") {
		t.Fatalf("expected no-progress stop message, got:\n%s", out.String())
	}
}

func TestRunLoopChainsRolesToHumanBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Full Loop"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		handoffPath := filepath.Join(".agents", task.Path, "handoffs", "2026-06-05T100100Z-handoff-to-reviewer.md")
		implementer := filepath.Join(cwd, "implementer.sh")
		implementerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"trap 'exit 0' INT TERM",
			"mkdir -p " + shellQuote(filepath.Dir(handoffPath)),
			"cat > " + shellQuote(handoffPath) + " <<'EOF'",
			"# Handoff: reviewer",
			"",
			"To: reviewer",
			"From: implementer",
			"",
			"Ready for review.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(implementer, []byte(implementerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		verificationPath := filepath.Join(".agents", task.Path, "verification", "2026-06-05T100200Z-checks.md")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"mkdir -p " + shellQuote(filepath.Dir(verificationPath)),
			"cat > " + shellQuote(verificationPath) + " <<'EOF'",
			"# Verification: checks",
			"",
			"Result: pass",
			"By: reviewer",
			"",
			"All checks pass.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("expected loop to reach human boundary, code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	got := out.String()
	for _, want := range []string{
		"running implementer...",
		"running reviewer...",
		"human approval required",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("loop output missing %q:\n%s", want, got)
		}
	}
}

func TestInteractiveLoopSimulatesAllRolesAndFiltersProgress(t *testing.T) {
	var out bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := initWorkspace(e, "share"); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"All Roles"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := addHandoff(e, []string{"--to", "coordinator", "Route this through every role."}, time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}

		coordinator := filepath.Join(cwd, "coordinator.sh")
		coordinatorBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"printf '%s\\n' '```agents-progress'",
			"printf '%s\\n' '{\"status\":\"routing work\",\"detail\":\"sending a ready task to implementer\"}'",
			"printf '%s\\n' '```'",
			"cat <<'EOF'",
			"Coordinator routed the task.",
			"",
			"```agents-handoff",
			"role: implementer",
			"ready: true",
			"text: Build the requested behavior and hand it to review.",
			"```",
			"EOF",
		}, "\n")
		if err := os.WriteFile(coordinator, []byte(coordinatorBody), 0o755); err != nil {
			t.Fatal(err)
		}

		implementer := filepath.Join(cwd, "implementer.sh")
		implementerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"printf '%s\\n' '```agents-progress'",
			"printf '%s\\n' '{\"status\":\"editing files\",\"detail\":\"making the requested change\"}'",
			"printf '%s\\n' '```'",
			"cat <<'EOF'",
			"Implementation complete.",
			"",
			"```agents-handoff",
			"role: reviewer",
			"text: Review the implemented behavior and checks.",
			"```",
			"EOF",
		}, "\n")
		if err := os.WriteFile(implementer, []byte(implementerBody), 0o755); err != nil {
			t.Fatal(err)
		}

		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"printf '%s\\n' '```agents-progress'",
			"printf '%s\\n' '{\"status\":\"running checks\",\"detail\":\"simulating reviewer verification\"}'",
			"printf '%s\\n' '```'",
			"cat <<'EOF'",
			"Review complete.",
			"",
			"```agents-verify",
			"{\"text\":\"simulated reviewer checks passed\",\"cmd\":\"printf ok\"}",
			"```",
			"EOF",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}

		cfg := strings.Join([]string{
			"roles:",
			"  coordinator: " + coordinator + " {prompt_file}",
			"  implementer: " + implementer + " {prompt_file}",
			"  reviewer: " + reviewer + " {prompt_file}",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}

		stop, err := runManagedLoop(e, &out, 3, false, nil, nil, loopDisplayInteractive, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if stop.Reason != "human" || stop.Runs != 3 {
			t.Fatalf("expected all roles to reach human boundary, got %+v", stop)
		}
		stats, err := readTaskStats(cwd, task.Path)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Handoffs != 3 || stats.Verification != 1 {
			t.Fatalf("unexpected task stats after simulated roles: %+v", stats)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
	got := ansiEscapes.ReplaceAllString(out.String(), "")
	for _, want := range []string{
		"Coordinator",
		"- Routing work: Sending a ready task to implementer",
		"Implementer",
		"- Editing files: Making the requested change",
		"Reviewer",
		"- Running checks: Simulating reviewer verification",
		"Coordinator routed the task.",
		"Implementation complete.",
		"Review complete.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("interactive loop output missing %q:\n%s", want, got)
		}
	}
	for _, leaked := range []string{"```agents-progress", `"status":"routing work"`, `"status":"editing files"`, `"status":"running checks"`} {
		if strings.Contains(got, leaked) {
			t.Fatalf("interactive loop leaked progress directive %q:\n%s", leaked, got)
		}
	}
}

func TestRunLoopJSONEventsStreamsLifecycle(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Event Loop"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		handoffPath := filepath.Join(".agents", task.Path, "handoffs", "2026-06-05T100100Z-handoff-to-reviewer.md")
		implementer := filepath.Join(cwd, "implementer.sh")
		implementerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"trap 'exit 0' INT TERM",
			"echo building",
			"mkdir -p " + shellQuote(filepath.Dir(handoffPath)),
			"cat > " + shellQuote(handoffPath) + " <<'EOF'",
			"# Handoff: reviewer",
			"",
			"To: reviewer",
			"From: implementer",
			"",
			"Ready for review.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(implementer, []byte(implementerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		verificationPath := filepath.Join(".agents", task.Path, "verification", "2026-06-05T100200Z-checks.md")
		reviewer := filepath.Join(cwd, "reviewer.sh")
		reviewerBody := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"mkdir -p " + shellQuote(filepath.Dir(verificationPath)),
			"cat > " + shellQuote(verificationPath) + " <<'EOF'",
			"# Verification: checks",
			"",
			"Result: pass",
			"By: reviewer",
			"",
			"All checks pass.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(reviewer, []byte(reviewerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--json-events"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("expected event loop to reach human boundary, code=%d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	var events []loopEvent
	sawOutputChunk := false
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev loopEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("non-JSON line in --json-events output: %q (%v)", line, err)
		}
		if ev.Time == "" {
			t.Fatalf("event missing time: %q", line)
		}
		if ev.Event == "output" {
			if ev.RunID == "" || ev.Role == "" || ev.Chunk == "" {
				t.Fatalf("output event missing run attribution: %q", line)
			}
			sawOutputChunk = sawOutputChunk || strings.Contains(ev.Chunk, "building")
			continue
		}
		events = append(events, ev)
	}
	if !sawOutputChunk {
		t.Fatalf("expected an output event carrying implementer stdout, got:\n%s", out.String())
	}
	wantSequence := []string{
		"state_changed", // implementer next
		"run_started",   // implementer
		"run_finished",
		"state_changed", // reviewer next
		"run_started",   // reviewer
		"run_finished",
		"state_changed", // human boundary
		"stopped",
	}
	if len(events) != len(wantSequence) {
		t.Fatalf("expected %d lifecycle events, got %d:\n%s", len(wantSequence), len(events), out.String())
	}
	for i, want := range wantSequence {
		if events[i].Event != want {
			t.Fatalf("event %d = %q, want %q:\n%s", i, events[i].Event, want, out.String())
		}
	}
	if events[1].Role != "implementer" || events[4].Role != "reviewer" {
		t.Fatalf("unexpected run roles: %q then %q", events[1].Role, events[4].Role)
	}
	if events[1].RunID == "" || events[1].RunID != events[2].RunID {
		t.Fatalf("run_started/run_finished must share a run id: %q vs %q", events[1].RunID, events[2].RunID)
	}
	last := events[len(events)-1]
	if last.Reason != "human" || last.Runs == nil || *last.Runs != 2 {
		t.Fatalf("expected stopped event with reason human after 2 runs, got %+v", last)
	}
	if last.State == nil || last.State.Boundary == "" {
		t.Fatalf("expected stopped event to carry boundary state, got %+v", last.State)
	}
}

func TestRunLoopJSONEventsClosesFailedRun(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Failing Run"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		implementer := filepath.Join(cwd, "implementer.sh")
		implementerBody := strings.Join([]string{
			"#!/bin/sh",
			"echo about to fail",
			"exit 1",
			"",
		}, "\n")
		if err := os.WriteFile(implementer, []byte(implementerBody), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + implementer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--json-events"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected failing role command to exit non-zero, stdout=%s", out.String())
	}
	var started, finished *loopEvent
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev loopEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("non-JSON line in --json-events output: %q (%v)", line, err)
		}
		switch ev.Event {
		case "run_started":
			started = &ev
		case "run_finished":
			finished = &ev
		}
	}
	if started == nil || finished == nil {
		t.Fatalf("expected run_started and run_finished events for a failed run, got:\n%s", out.String())
	}
	if finished.RunID == "" || finished.RunID != started.RunID {
		t.Fatalf("failed run_finished must share the run id: %q vs %q", started.RunID, finished.RunID)
	}
	if finished.Error == "" || !strings.Contains(finished.Error, "implementer command failed") {
		t.Fatalf("expected run_finished to carry the failure error, got %+v", finished)
	}
}

func TestRunPersistsCleanedTaskRunActivity(t *testing.T) {
	var out, errOut bytes.Buffer
	var cwdSeen string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		cwdSeen = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Clean Run Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		implementer := filepath.Join(cwd, "implementer.sh")
		body := strings.Join([]string{
			"#!/bin/sh",
			"set -eu",
			"echo 'run id: raw-provider-id'",
			"echo 'run log: .agents/runs/logs/raw.log'",
			"echo 'Still running... 20s'",
			"echo 'implemented clean watch output'",
			"mkdir -p .agents/tasks/2026-06-05-001-clean-run-activity/handoffs",
			"cat > .agents/tasks/2026-06-05-001-clean-run-activity/handoffs/2026-06-05T100100Z-handoff-to-reviewer.md <<'EOF'",
			"# Handoff: reviewer",
			"",
			"To: reviewer",
			"From: implementer",
			"",
			"Ready.",
			"EOF",
			"",
		}, "\n")
		if err := os.WriteFile(implementer, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: \n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--max-iterations", "1"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 || !strings.Contains(out.String(), "Loop paused after 1 role runs") {
		t.Fatalf("expected run to pause at max-runs after one role, code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	records := readTestRunActivity(t, filepath.Join(cwdSeen, ".agents", "tasks", "2026-06-05-001-clean-run-activity", "runs"))
	if len(records) == 0 {
		t.Fatal("expected run activity records")
	}
	var sawStart, sawMessage, sawFinish bool
	var allText strings.Builder
	for _, rec := range records {
		allText.WriteString(rec.Text)
		switch rec.Event {
		case "run_started":
			sawStart = true
		case "message":
			sawMessage = sawMessage || strings.Contains(rec.Text, "implemented clean watch output")
		case "run_finished":
			sawFinish = rec.Elapsed != ""
		}
	}
	if !sawStart || !sawMessage || !sawFinish {
		t.Fatalf("expected start/message/finished records with elapsed, got %+v", records)
	}
	if text := allText.String(); strings.Contains(text, "raw-provider-id") || strings.Contains(text, "raw.log") || strings.Contains(text, "Still running") {
		t.Fatalf("activity leaked raw/noisy output: %q", text)
	}
}

func TestRunActivityCoalescesTokenStreamFragments(t *testing.T) {
	dir := t.TempDir()
	sink := &runActivitySink{
		dir:     dir,
		starts:  make(map[string]time.Time),
		agents:  make(map[string]string),
		pending: make(map[string][]string),
	}
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"Watching\n",
		"the\n",
		"run\n",
		"activity\n",
		"Watching the run activity render clean progress lines.\n",
		"Running: go test ./...\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	records := readTestRunActivity(t, dir)
	var messages []string
	for _, rec := range records {
		if rec.Event == "message" {
			messages = append(messages, rec.Text)
		}
	}
	got := strings.Join(messages, "\n")
	for _, fragment := range []string{"\nWatching\n", "\nthe\n", "\nrun\n", "\nactivity\n"} {
		if strings.Contains("\n"+got+"\n", fragment) {
			t.Fatalf("activity persisted token fragment %q:\n%s", fragment, got)
		}
	}
	for _, want := range []string{"Watching the run activity render clean progress lines.", "Running: go test ./..."} {
		if !strings.Contains(got, want) {
			t.Fatalf("activity missing %q:\n%s", want, got)
		}
	}
}

func TestRunActivityCoalescesSplitSentenceBeforeCompleteMessage(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"I ’ll pick up the task state first , inspect the latest hand off and the relevant CLI output /render\n",
		"ing paths , then make only narrow UX /test\n",
		"changes if the dog food evidence points to a concrete issue\n.\n",
		"I’ll pick up the task state first, inspect the latest handoff and the relevant CLI output/rendering paths, then make only narrow UX/test changes if the dogfood evidence points to a concrete issue.\n",
		"Reading: handoff.md\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	messages := readTestRunActivityMessages(t, dir)
	if len(messages) != 2 {
		t.Fatalf("expected complete sentence plus progress line, got %#v", messages)
	}
	want := "I’ll pick up the task state first, inspect the latest handoff and the relevant CLI output/rendering paths, then make only narrow UX/test changes if the dogfood evidence points to a concrete issue."
	if messages[0] != want {
		t.Fatalf("message 0 = %q, want %q (all messages: %#v)", messages[0], want, messages)
	}
	if messages[1] != "Reading: handoff.md" {
		t.Fatalf("expected progress line to be preserved, got %#v", messages)
	}
}

func TestRunActivityCoalescesCommandAndFenceFragments(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"go\n",
		"test\n",
		"./...\n",
		"```\n",
		"bash\n",
		"go\n",
		"test\n",
		"./...\n",
		"```\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	messages := readTestRunActivityMessages(t, dir)
	got := strings.Join(messages, "\n---\n")
	for _, want := range []string{"go test ./...", "```bash\ngo test ./...\n```"} {
		if !strings.Contains(got, want) {
			t.Fatalf("activity missing coalesced fragment %q:\n%s", want, got)
		}
	}
	for _, leaked := range []string{"\ngo\n", "\ntest\n", "\n./...\n---\n```"} {
		if strings.Contains("\n"+got+"\n", leaked) {
			t.Fatalf("activity persisted split fragment %q:\n%s", leaked, got)
		}
	}
}

func TestRunActivityCoalescesFencedTokenFragments(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"```\n",
		"sh\n",
		"go\n",
		"test\n",
		"./...\n",
		"```\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	messages := readTestRunActivityMessages(t, dir)
	got := strings.Join(messages, "\n")
	want := "```sh\ngo test ./...\n```"
	if got != want {
		t.Fatalf("fenced token fragments = %q, want %q", got, want)
	}
	for _, fragment := range []string{"\nsh\n", "\ngo\n", "\ntest\n", "\n./...\n"} {
		if strings.Contains("\n"+got+"\n", fragment) {
			t.Fatalf("activity persisted fenced token fragment %q:\n%s", fragment, got)
		}
	}
}

func TestRunActivitySuppressesDirectiveFences(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"Implemented recorder changes.",
		"```agents-progress",
		`{"status":"Running checks","detail":"Executing go test"}`,
		"```",
		"```agents-handoff",
		`{"role":"reviewer","text":"Review structured activity recorder."}`,
		"```",
		"```agents-verify",
		`{"text":"go test ./... passed","cmd":"go test ./..."}`,
		"```",
		"```agents-custom",
		`{"text":"future directive shape"}`,
		"```",
		"Ready for review.",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk + "\n"})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	got := strings.Join(readTestRunActivityMessages(t, dir), "\n")
	for _, unwanted := range []string{"agents-progress", "agents-handoff", "agents-verify", "agents-custom", `"role":"reviewer"`, `"cmd":"go test ./..."`, "future directive shape"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("activity leaked directive fragment %q:\n%s", unwanted, got)
		}
	}
	for _, want := range []string{"Implemented recorder changes.", "Ready for review."} {
		if !strings.Contains(got, want) {
			t.Fatalf("activity missing %q:\n%s", want, got)
		}
	}
}

func TestRunActivityNormalizesCommandLocalPaths(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: "Running: GOCACHE=/var/folders/_r/6vpq9cdn41nf2qznd89khv5m0000gn/T/tmp.HgDXDsvtUu go test ./...\n"})
	sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: "Command: python /tmp/agents-check-123/run.py\n"})
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	got := strings.Join(readTestRunActivityMessages(t, dir), "\n")
	for _, want := range []string{"GOCACHE=<isolated-cache> go test ./...", "Command: python <temp-path>"} {
		if !strings.Contains(got, want) {
			t.Fatalf("activity missing normalized command %q:\n%s", want, got)
		}
	}
	for _, leaked := range []string{"/var/folders/", "/tmp/agents-check-123"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("activity leaked local path %q:\n%s", leaked, got)
		}
	}
	bare := "go test /tmp/not-a-structured-command"
	if got := normalizeRunActivityEventText(runActivityMessage, bare); got != bare {
		t.Fatalf("bare command-like message was normalized: got %q, want %q", got, bare)
	}
}

func TestRunActivityPreservesSplitCommandWithNormalizedCache(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"GOCACHE=/var/folders/_r/6vpq9cdn41nf2qznd89khv5m0000gn/T/tmp.HgDXDsvtUu\n",
		"go\n",
		"test\n",
		"./...\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	messages := readTestRunActivityMessages(t, dir)
	got := strings.Join(messages, "\n")
	want := "GOCACHE=<isolated-cache> go test ./..."
	if got != want {
		t.Fatalf("split command = %#v, want %q", messages, want)
	}
}

func TestRunActivitySuppressesDirtyDuplicateSummary(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"Summary: updated run activity clean up , command normal izing , and directive filter\n",
		"ing.\n",
		"Summary: updated run activity cleanup, command normalizing, and directive filtering.\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	messages := readTestRunActivityMessages(t, dir)
	if len(messages) != 1 {
		t.Fatalf("expected only clean summary, got %#v", messages)
	}
	want := "Summary: updated run activity cleanup, command normalizing, and directive filtering."
	if messages[0] != want {
		t.Fatalf("summary = %q, want %q", messages[0], want)
	}
}

func TestRunActivityPreservesShortProgressLines(t *testing.T) {
	dir := t.TempDir()
	sink := newTestRunActivitySink(dir)
	sink.handle(loopEvent{Event: "run_started", RunID: "r1", Role: "implementer", Agent: "agent"})
	for _, chunk := range []string{
		"Reading files\n",
		"Running checks\n",
		"Watching\n",
		"the\n",
		"run\n",
		"activity\n",
		"Watching the run activity render clean progress lines.\n",
	} {
		sink.handle(loopEvent{Event: "output", RunID: "r1", Role: "implementer", Chunk: chunk})
	}
	sink.handle(loopEvent{Event: "run_finished", RunID: "r1", Role: "implementer", Agent: "agent"})

	messages := readTestRunActivityMessages(t, dir)
	if len(messages) != 3 {
		t.Fatalf("expected short progress lines plus coalesced full sentence, got %#v", messages)
	}
	for i, want := range []string{
		"Reading files",
		"Running checks",
		"Watching the run activity render clean progress lines.",
	} {
		if messages[i] != want {
			t.Fatalf("message %d = %q, want %q (all messages: %#v)", i, messages[i], want, messages)
		}
	}
}

func newTestRunActivitySink(dir string) *runActivitySink {
	return &runActivitySink{
		dir:     dir,
		starts:  make(map[string]time.Time),
		agents:  make(map[string]string),
		pending: make(map[string][]string),
	}
}

func readTestRunActivityMessages(t *testing.T, dir string) []string {
	t.Helper()

	records := readTestRunActivity(t, dir)
	var messages []string
	for _, rec := range records {
		if rec.Event == "message" {
			messages = append(messages, rec.Text)
		}
	}
	return messages
}

func TestRunPersistsFailedRunFinishedActivity(t *testing.T) {
	var out, errOut bytes.Buffer
	var cwdSeen string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		cwdSeen = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		if _, err := openTask(e, []string{"Failed Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		implementer := filepath.Join(cwd, "implementer.sh")
		if err := os.WriteFile(implementer, []byte("#!/bin/sh\necho failing\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + implementer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected failing run to exit non-zero")
	}
	records := readTestRunActivity(t, filepath.Join(cwdSeen, ".agents", "tasks", "2026-06-05-001-failed-activity", "runs"))
	var failed *runActivityRecord
	for i := range records {
		if records[i].Event == "run_finished" {
			failed = &records[i]
		}
	}
	if failed == nil || failed.Status != "failed" || !strings.Contains(failed.Error, "implementer command failed") {
		t.Fatalf("expected failed run_finished activity, got %+v", records)
	}
}

func TestRunOncePersistsReviewerRunActivity(t *testing.T) {
	var out, errOut bytes.Buffer
	var cwdSeen string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		cwdSeen = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"One Shot Reviewer Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		handoffDir := filepath.Join(cwd, ".agents", task.Path, "handoffs")
		if err := os.MkdirAll(handoffDir, 0o755); err != nil {
			t.Fatal(err)
		}
		handoff := strings.Join([]string{
			"# Handoff: reviewer",
			"",
			"To: reviewer",
			"From: implementer",
			"",
			"Review the one-shot run.",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(handoffDir, "2026-06-05T100100Z-handoff-to-reviewer.md"), []byte(handoff), 0o644); err != nil {
			t.Fatal(err)
		}
		reviewer := filepath.Join(cwd, "reviewer.sh")
		if err := os.WriteFile(reviewer, []byte("#!/bin/sh\necho reviewed one-shot activity\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: \n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"run", "--once"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		out.Reset()
		errOut.Reset()
		code = Run([]string{"runs"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		if got := out.String(); !strings.Contains(got, "Reviewer started") || !strings.Contains(got, "reviewed one-shot activity") || !strings.Contains(got, "finished") {
			t.Fatalf("unexpected runs output:\n%s", got)
		}
		out.Reset()
		errOut.Reset()
		code = Run([]string{"watch"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		if got := out.String(); !strings.Contains(got, "Reviewer started") || !strings.Contains(got, "reviewed one-shot activity") {
			t.Fatalf("unexpected watch output:\n%s", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("run --once failed: stdout=%s stderr=%s", out.String(), errOut.String())
	}
	records := readTestRunActivity(t, filepath.Join(cwdSeen, ".agents", "tasks", "2026-06-05-001-one-shot-reviewer-activity", "runs"))
	var sawStart, sawMessage, sawFinish bool
	for _, rec := range records {
		switch rec.Event {
		case "run_started":
			sawStart = rec.Role == "reviewer"
		case "message":
			sawMessage = strings.Contains(rec.Text, "reviewed one-shot activity")
		case "run_finished":
			sawFinish = rec.Status == "finished"
		}
	}
	if !sawStart || !sawMessage || !sawFinish {
		t.Fatalf("expected reviewer start/message/finished activity, got %+v", records)
	}
}

func TestRunsAndWatchDisplayRunActivity(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Display Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(cwd, ".agents", task.Path, "runs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(dir, "r1.jsonl"), runActivityRecord{Event: "run_started", Time: "2026-06-05T10:01:00Z", RunID: "r1", Role: "implementer", Agent: "codex"}); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(dir, "r1.jsonl"), runActivityRecord{Event: "message", Time: "2026-06-05T10:01:01Z", RunID: "r1", Text: "edited files"}); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(dir, "r1.jsonl"), runActivityRecord{Event: "run_finished", Time: "2026-06-05T10:01:02Z", RunID: "r1", Status: "finished", Elapsed: "2s"}); err != nil {
			t.Fatal(err)
		}
		code := Run([]string{"runs"}, bytes.NewBuffer(nil), &out, &errOut)
		if code != 0 {
			return code
		}
		if got := out.String(); !strings.Contains(got, "Task: Display Activity") || !strings.Contains(got, "Implementer started with codex") || !strings.Contains(got, "edited files") || !strings.Contains(got, "finished after 2s") {
			t.Fatalf("unexpected runs output:\n%s", got)
		}
		out.Reset()
		return Run([]string{"watch"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("watch failed: %s", errOut.String())
	}
	if got := out.String(); !strings.Contains(got, "Task: Display Activity") || !strings.Contains(got, "Follow mode shows persisted activity") {
		t.Fatalf("unexpected watch output:\n%s", got)
	}
}

func TestWatchShowsHumanApprovalBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Ready Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		taskDir := filepath.Join(cwd, stateDir, task.Path)
		verificationDir := filepath.Join(taskDir, "verification")
		if err := os.MkdirAll(verificationDir, 0o755); err != nil {
			t.Fatal(err)
		}
		verification := "# Verification: checks\n\nResult: pass\nBy: reviewer\n\nchecks passed\n"
		if err := os.WriteFile(filepath.Join(verificationDir, "2026-06-05T100100Z-checks.md"), []byte(verification), 0o644); err != nil {
			t.Fatal(err)
		}
		runsDir := filepath.Join(taskDir, "runs")
		if err := os.MkdirAll(runsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(runsDir, "r1.jsonl"), runActivityRecord{Event: "run_started", Time: "2026-06-05T10:00:00Z", RunID: "r1", Role: "reviewer", Agent: "codex"}); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(runsDir, "r1.jsonl"), runActivityRecord{Event: "run_finished", Time: "2026-06-05T10:00:01Z", RunID: "r1", Status: "finished"}); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"watch"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("watch failed: %s", errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"Task: Ready Activity",
		"Ready for you: approve archive, commit, or next task.",
		"Reviewer started",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("watch output missing %q:\n%s", want, got)
		}
	}
}

func TestRunsSuppressesHumanApprovalBoundary(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Ready Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		taskDir := filepath.Join(cwd, stateDir, task.Path)
		verificationDir := filepath.Join(taskDir, "verification")
		if err := os.MkdirAll(verificationDir, 0o755); err != nil {
			t.Fatal(err)
		}
		verification := "# Verification: checks\n\nResult: pass\nBy: reviewer\n\nchecks passed\n"
		if err := os.WriteFile(filepath.Join(verificationDir, "2026-06-05T100100Z-checks.md"), []byte(verification), 0o644); err != nil {
			t.Fatal(err)
		}
		runsDir := filepath.Join(taskDir, "runs")
		if err := os.MkdirAll(runsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(runsDir, "r1.jsonl"), runActivityRecord{Event: "run_started", Time: "2026-06-05T10:00:00Z", RunID: "r1", Role: "reviewer", Agent: "codex"}); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(runsDir, "r1.jsonl"), runActivityRecord{Event: "run_finished", Time: "2026-06-05T10:00:01Z", RunID: "r1", Status: "finished"}); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"runs"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("runs failed: %s", errOut.String())
	}
	got := out.String()
	if strings.Contains(got, "Ready for you: approve archive, commit, or next task.") {
		t.Fatalf("runs should not show human boundary cue:\n%s", got)
	}
	for _, want := range []string{
		"Task: Ready Activity",
		"Reviewer started",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("runs output missing %q:\n%s", want, got)
		}
	}
}

func TestRunActivityRendersMarkdownOnlyForTTY(t *testing.T) {
	text := "## Status\n\n- **Task** routing\n\n```sh\ngo test ./...\n```\n"

	var ttyOut bytes.Buffer
	printRunActivityRecord(&ttyOut, runActivityRecord{Event: "message", Text: text}, true)
	ttyPlain := ansiEscapes.ReplaceAllString(ttyOut.String(), "")
	for _, want := range []string{"Status", "Task routing", "go test ./..."} {
		if !strings.Contains(ttyPlain, want) {
			t.Fatalf("TTY markdown output missing %q:\n%s", want, ttyPlain)
		}
	}
	for _, raw := range []string{"## Status", "**Task**", "```sh"} {
		if strings.Contains(ttyPlain, raw) {
			t.Fatalf("TTY markdown output kept raw markdown %q:\n%s", raw, ttyPlain)
		}
	}

	var scriptOut bytes.Buffer
	printRunActivityRecord(&scriptOut, runActivityRecord{Event: "message", Text: text}, false)
	script := scriptOut.String()
	for _, want := range []string{"  ## Status", "  - **Task** routing", "  ```sh", "  go test ./..."} {
		if !strings.Contains(script, want) {
			t.Fatalf("script output missing stable raw line %q:\n%s", want, script)
		}
	}
}

func TestWatchFollowStartingEmptyKeepsPolling(t *testing.T) {
	var out bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json"), isTTY: true}
		if _, err := openTask(e, []string{"Empty Follow Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		oldFollow := followRunActivityFunc
		defer func() { followRunActivityFunc = oldFollow }()
		followRunActivityFunc = func(out io.Writer, dir string, printed int, renderMarkdown bool) error {
			if printed != 0 {
				t.Fatalf("expected empty follow to start at printed=0, got %d", printed)
			}
			if !renderMarkdown {
				t.Fatal("expected TTY watch follow to render markdown")
			}
			fmt.Fprintln(out, "follow started")
			return nil
		}
		if err := printRunActivity(&out, e, true, true); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("watch follow setup failed")
	}
	if got := out.String(); !strings.Contains(got, "No run activity for Empty Follow Activity yet.") || !strings.Contains(got, "follow started") {
		t.Fatalf("unexpected empty follow output:\n%s", got)
	}
}

func TestFollowRunActivityPollsAfterStartingEmpty(t *testing.T) {
	var out lockedTestBuffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Empty Follow Activity"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(cwd, ".agents", task.Path, "runs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}

		ticks := make(chan time.Time)
		interrupts := make(chan os.Signal, 1)
		errs := make(chan error, 1)
		go func() {
			errs <- followRunActivityUntilInterrupted(&out, dir, 0, ticks, interrupts, false)
		}()

		if err := appendRunActivityRecord(filepath.Join(dir, "r1.jsonl"), runActivityRecord{Event: "run_started", Time: "2026-06-05T10:01:00Z", RunID: "r1", Role: "implementer", Agent: "codex"}); err != nil {
			t.Fatal(err)
		}
		ticks <- time.Now()
		waitForTestCondition(t, func() bool {
			return strings.Contains(out.String(), "[r1] Implementer started with codex")
		}, "watch follow output")

		interrupts <- os.Interrupt
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("watch follow did not stop after interrupt")
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("watch follow setup failed")
	}
	if got := out.String(); !strings.Contains(got, "[r1] Implementer started with codex") || !strings.Contains(got, "Stopped watching.") {
		t.Fatalf("unexpected follow output:\n%s", got)
	}
}

type lockedTestBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func waitForTestCondition(t *testing.T, condition func() bool, name string) {
	t.Helper()
	deadline := time.After(time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s", name)
		case <-tick.C:
		}
	}
}

func TestArchiveSummaryCountsRunActivity(t *testing.T) {
	var cwdSeen string
	code := withTempProcessEnv(t, func(home, cwd string) int {
		cwdSeen = cwd
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Archive Runs"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(cwd, ".agents", task.Path, "runs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(dir, "r1.jsonl"), runActivityRecord{Event: "run_started", Time: "2026-06-05T10:01:00Z", RunID: "r1"}); err != nil {
			t.Fatal(err)
		}
		record, err := archiveActiveTask(e, time.Date(2026, 6, 5, 11, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if record.Path != filepath.Join("archive", "2026-06-05-001-archive-runs") {
			t.Fatalf("unexpected archive path: %s", record.Path)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("archive setup failed")
	}
	summary, err := os.ReadFile(filepath.Join(cwdSeen, ".agents", "archive", "2026-06-05-001-archive-runs", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(summary), "- run activity records: 1") {
		t.Fatalf("archive summary missing run activity count:\n%s", string(summary))
	}
}

func TestRunRejectsJSONEventsCombinations(t *testing.T) {
	for _, args := range [][]string{
		{"run", "--json-events", "--json"},
		{"run", "--json-events", "--once"},
	} {
		var out, errOut bytes.Buffer
		code := withTempProcessEnv(t, func(home, cwd string) int {
			return Run(args, bytes.NewBuffer(nil), &out, &errOut)
		})
		if code != 2 {
			t.Fatalf("%v: expected usage error exit 2, got %d stderr=%s", args, code, errOut.String())
		}
		if !strings.Contains(errOut.String(), "--json-events cannot be combined") {
			t.Fatalf("%v: expected combination error, got: %s", args, errOut.String())
		}
	}
}

func readTestRunActivity(t *testing.T, dir string) []runActivityRecord {
	t.Helper()
	records, err := readRunActivityRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

// handoffPingPongScript writes a handoff to the given target with a fresh
// timestamp on every run: alternating targets look like progress each round,
// so the loop only stops at its run budget.
func handoffPingPongScript(handoffDir, target, countFile, stampSuffix string) string {
	return strings.Join([]string{
		"#!/bin/sh",
		"set -eu",
		"trap 'exit 0' INT TERM",
		"i=$(cat " + shellQuote(countFile) + " 2>/dev/null || echo 0)",
		"i=$((i+1))",
		"echo $i > " + shellQuote(countFile),
		"mkdir -p " + shellQuote(handoffDir),
		"cat > " + shellQuote(handoffDir) + "/2026-06-05T1002${i}" + stampSuffix + "Z-loop.md <<'EOF'",
		"# Handoff: " + target,
		"",
		"To: " + target,
		"",
		"Keep going.",
		"EOF",
		"",
	}, "\n")
}

func TestRunLoopStopsAtMaxIterations(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Churning Loop"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		handoffDir := filepath.Join(".agents", task.Path, "handoffs")
		// Implementer and reviewer keep handing off to each other without
		// recording findings or verification: never converging, but each
		// round changes the handoff target, so it is not same-target churn.
		implementer := filepath.Join(cwd, "implementer.sh")
		if err := os.WriteFile(implementer, []byte(handoffPingPongScript(handoffDir, "reviewer", "impl-count", "1")), 0o755); err != nil {
			t.Fatal(err)
		}
		reviewer := filepath.Join(cwd, "reviewer.sh")
		if err := os.WriteFile(reviewer, []byte(handoffPingPongScript(handoffDir, "implementer", "rev-count", "2")), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + implementer + " {prompt_file}\n  reviewer: " + reviewer + " {prompt_file}\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run", "--max-iterations", "2"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 1 {
		t.Fatalf("expected max-iterations stop to exit 1, got %d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "Loop paused after 2 role runs") {
		t.Fatalf("expected max-iterations stop message, got:\n%s", out.String())
	}
}

func TestRunLoopStopsOnRepeatedSameTargetHandoffs(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"Handoff Churn"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		handoffDir := filepath.Join(".agents", task.Path, "handoffs")
		// A do-nothing implementer that keeps writing handoffs to the same
		// target: new chunk names every round, but no findings or
		// verification movement. The loop must treat this as no progress.
		script := filepath.Join(cwd, "implementer.sh")
		if err := os.WriteFile(script, []byte(handoffPingPongScript(handoffDir, "implementer", "count", "0")), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "roles:\n  implementer: " + script + " {prompt_file}\n  reviewer: codex\n  coordinator: codex\n"
		if err := os.WriteFile(filepath.Join(cwd, ".agents", "config.yml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		return Run([]string{"run"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code != 1 {
		t.Fatalf("expected handoff churn to exit 1, got %d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "did not record new task progress") {
		t.Fatalf("expected no-progress stop message, got:\n%s", out.String())
	}
}

func TestAgentDescriptorQualifiesModel(t *testing.T) {
	cases := []struct {
		agent    string
		settings agentSettings
		want     string
	}{
		{"codex", agentSettings{CodexModel: "gpt-5.5", CodexReasoning: "high"}, "codex (model gpt-5.5, reasoning high)"},
		{"claude", agentSettings{ClaudeModel: "opus", ClaudeEffort: "xhigh"}, "claude (model opus, reasoning xhigh)"},
		{"agent", agentSettings{CursorModel: "gpt-5"}, "agent (model gpt-5)"},
		{"cursor", agentSettings{}, "cursor (model provider default)"},
		{"gemini", agentSettings{GeminiModel: "gemini-3-pro"}, "gemini (model gemini-3-pro)"},
		{"agy", agentSettings{AntigravityModel: "Gemini 3.5 Flash (Medium)"}, "agy (model Gemini 3.5 Flash (Medium))"},
		{"antigravity", agentSettings{AntigravityModel: "Gemini 3.1 Pro (High)"}, "antigravity (model Gemini 3.1 Pro (High))"},
		{"my-agent {prompt_file}", agentSettings{}, "my-agent {prompt_file} (custom command)"},
		{"", agentSettings{}, ""},
	}
	for _, tc := range cases {
		if got := agentDescriptor(tc.agent, tc.settings); got != tc.want {
			t.Fatalf("agentDescriptor(%q) = %q, want %q", tc.agent, got, tc.want)
		}
	}
}

func TestChunksRecordAgentDescriptor(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Model Attribution"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGENTS_ACTOR", "reviewer")
		t.Setenv("AGENTS_AGENT", "codex (model gpt-5.5, reasoning high)")
		if code := Run([]string{"finding", "add", "an issue"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("finding add code=%d stderr=%s", code, errOut.String())
		}
		if code := Run([]string{"verify", "checked it"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("verify code=%d stderr=%s", code, errOut.String())
		}
		for _, dir := range []string{"findings", "verification"} {
			entries, err := os.ReadDir(filepath.Join(cwd, ".agents", task.Path, dir))
			if err != nil || len(entries) == 0 {
				t.Fatalf("expected %s chunk, err=%v", dir, err)
			}
			data, err := os.ReadFile(filepath.Join(cwd, ".agents", task.Path, dir, entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "Agent: codex (model gpt-5.5, reasoning high)") {
				t.Fatalf("%s chunk missing qualified agent line:\n%s", dir, string(data))
			}
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestTaskChunkSettersUpdateTaskState(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		task, err := openTask(e, []string{"Maintained Task"}, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		for _, set := range [][]string{
			{"task", "scope", "CLI surface and loop state only"},
			{"task", "status", "Setters implemented; tests pending"},
			{"task", "next", "Run the suite and hand off to reviewer"},
		} {
			if code := Run(set, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
				t.Fatalf("%v code=%d stderr=%s", set, code, errOut.String())
			}
		}
		checks := []struct {
			file, want string
		}{
			{"scope.md", "# Scope\n\nCLI surface and loop state only\n"},
			{"status.md", "# Status\n\nSetters implemented; tests pending\n"},
			{"next.md", "# Next\n\nRun the suite and hand off to reviewer\n"},
		}
		for _, check := range checks {
			data, err := os.ReadFile(filepath.Join(cwd, ".agents", task.Path, check.file))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != check.want {
				t.Fatalf("%s = %q, want %q", check.file, string(data), check.want)
			}
		}
		// The next line should surface in status output.
		out.Reset()
		if code := Run([]string{"status"}, bytes.NewBuffer(nil), &out, &errOut); code != 0 {
			t.Fatalf("status code=%d stderr=%s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "next: Run the suite and hand off to reviewer") {
			t.Fatalf("status missing updated next line:\n%s", out.String())
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("withTempProcessEnv code=%d", code)
	}
}

func TestTaskChunkSetterRequiresActiveTask(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"task", "status", "no task yet"}, bytes.NewBuffer(nil), &out, &errOut)
	})
	if code == 0 {
		t.Fatalf("expected task status without active task to fail")
	}
	if !strings.Contains(errOut.String(), "no active task") {
		t.Fatalf("expected active task error, got %q", errOut.String())
	}
}

func TestParseRunArgs(t *testing.T) {
	flags, err := parseRunArgs([]string{"--max-iterations", "4", "--once", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.JSON || !flags.Once || flags.MaxRuns != 4 {
		t.Fatalf("unexpected flags: %+v", flags)
	}
	if _, err := parseRunArgs([]string{"--max-iterations", "zero"}); err == nil {
		t.Fatal("expected invalid max-iterations to fail")
	}
	if _, err := parseRunArgs([]string{"--nope"}); err == nil {
		t.Fatal("expected unknown flag to fail")
	}
}

func TestMCPInitializeListsRequestedTools(t *testing.T) {
	var out, errOut bytes.Buffer
	input := mcpTestFrames(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	)
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run mcp code=%d stderr=%s", code, errOut.String())
	}
	assertMCPTestResponseFraming(t, out.String(), "content-length")
	responses := decodeMCPTestResponses(t, out.String())
	if len(responses) != 2 {
		t.Fatalf("expected two responses, got %d: %s", len(responses), out.String())
	}
	if got := responses[0]["result"].(map[string]any)["serverInfo"].(map[string]any)["name"]; got != "agents" {
		t.Fatalf("unexpected server name: %v", got)
	}
	assertMCPToolsListResponse(t, responses[1])
}

func TestMCPAcceptsLineDelimitedJSONInput(t *testing.T) {
	var out, errOut bytes.Buffer
	input := mcpTestLines(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	)
	code := withTempProcessEnv(t, func(home, cwd string) int {
		return Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run mcp code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	assertMCPTestResponseFraming(t, out.String(), "line")
	responses := decodeMCPTestResponses(t, out.String())
	if len(responses) != 2 {
		t.Fatalf("expected initialize and tools/list responses, got %d: %s", len(responses), out.String())
	}
	if got := responses[0]["result"].(map[string]any)["serverInfo"].(map[string]any)["name"]; got != "agents" {
		t.Fatalf("unexpected server name: %v", got)
	}
	assertMCPToolsListResponse(t, responses[1])
}

func TestMCPToolsWrapTaskStateCommands(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"MCP State"}, time.Date(2026, 6, 12, 16, 30, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		input := mcpTestFrames(
			mcpToolCallLine(1, "add_decision", map[string]any{"text": "MCP wraps CLI state"}),
			mcpToolCallLine(2, "add_handoff", map[string]any{"to": "reviewer", "text": "Review MCP surface"}),
			mcpToolCallLine(3, "add_finding", map[string]any{"text": "missing tool test", "severity": "high", "by": "reviewer"}),
			mcpToolCallLine(4, "status", map[string]any{}),
			mcpToolCallLine(5, "archive", map[string]any{}),
		)
		return Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run mcp code=%d stderr=%s", code, errOut.String())
	}
	responses := decodeMCPTestResponses(t, out.String())
	statusPayload := decodeMCPToolText(t, responses[3])
	task := statusPayload["active_task"].(map[string]any)
	if got := task["records"].(map[string]any)["decisions"]; got != float64(1) {
		t.Fatalf("expected one decision, got %+v", statusPayload)
	}
	if got := task["records"].(map[string]any)["handoffs"]; got != float64(1) {
		t.Fatalf("expected one handoff, got %+v", statusPayload)
	}
	if got := task["findings"].(map[string]any)["open"]; got != float64(1) {
		t.Fatalf("expected one open finding, got %+v", statusPayload)
	}
	archived := decodeMCPToolText(t, responses[4])
	if got := archived["title"]; got != "MCP State" {
		t.Fatalf("expected archive tool to archive active task, got %+v", archived)
	}
	if got := archived["preserved_decisions"]; got != float64(1) {
		t.Fatalf("expected archive tool to report preserved decisions, got %+v", archived)
	}
	if got := archived["preserved_findings"]; got != float64(1) {
		t.Fatalf("expected archive tool to report preserved findings, got %+v", archived)
	}
	if got := archived["unresolved_findings"]; got != float64(1) {
		t.Fatalf("expected archive tool to report unresolved findings, got %+v", archived)
	}
}

func TestMCPAgentInboxRoundTrip(t *testing.T) {
	var out, errOut bytes.Buffer
	var status map[string]any
	code := withTempProcessEnv(t, func(home, cwd string) int {
		t.Setenv("AGENTS_ACTOR", "cursor-one")
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"MCP Inbox"}, time.Date(2026, 7, 21, 11, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		input := mcpTestFrames(
			mcpToolCallLine(1, "agent_add", map[string]any{"name": "cursor-one", "role": "implementer", "harness": "cursor"}),
			mcpToolCallLine(2, "agent_add", map[string]any{"name": "codex-review", "role": "reviewer", "harness": "codex"}),
			mcpToolCallLine(3, "agent_list", map[string]any{}),
			mcpToolCallLine(4, "add_handoff", map[string]any{"to": "implementer", "agent": "cursor-one", "text": "Handle MCP-directed work"}),
			mcpToolCallLine(5, "add_handoff", map[string]any{"to": "reviewer", "agent": "codex-review", "text": "Explicit override work"}),
			mcpToolCallLine(6, "inbox_list", map[string]any{}),
			mcpToolCallLine(7, "inbox_list", map[string]any{"as": "codex-review"}),
		)
		if code := Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut); code != 0 {
			return code
		}
		responses := decodeMCPTestResponses(t, out.String())
		agents := decodeMCPToolText(t, responses[2])
		if !strings.Contains(fmt.Sprint(agents), "cursor-one") {
			t.Fatalf("agent_list missing registered agent: %+v", agents)
		}
		direct := decodeMCPToolText(t, responses[3])
		data, err := os.ReadFile(filepath.Join(cwd, stateDir, direct["path"].(string)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "From: cursor-one") {
			t.Fatalf("expected default MCP actor attribution, got:\n%s", string(data))
		}
		inbox := decodeMCPToolText(t, responses[5])
		items := inbox["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected one inbox item, got %+v", inbox)
		}
		id := items[0].(map[string]any)["id"].(string)
		overrideInbox := decodeMCPToolText(t, responses[6])
		if got := overrideInbox["agent"]; got != "codex-review" || len(overrideInbox["items"].([]any)) != 1 {
			t.Fatalf("expected explicit inbox override, got %+v", overrideInbox)
		}
		out.Reset()
		errOut.Reset()
		input = mcpTestFrames(
			mcpToolCallLine(8, "inbox_consume", map[string]any{"id": id}),
			mcpToolCallLine(9, "status", map[string]any{}),
		)
		if code := Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut); code != 0 {
			return code
		}
		responses = decodeMCPTestResponses(t, out.String())
		consumed := decodeMCPToolText(t, responses[0])
		if consumed["agent"] != "cursor-one" || consumed["consumed"] != float64(1) {
			t.Fatalf("expected default consume identity, got %+v", consumed)
		}
		status = decodeMCPToolText(t, responses[1])
		return 0
	})
	if code != 0 {
		t.Fatalf("Run mcp code=%d stderr=%s", code, errOut.String())
	}
	task := status["active_task"].(map[string]any)
	statusAgents := task["agents"].([]any)
	sawCursorConsumed := false
	for _, entry := range statusAgents {
		agent := entry.(map[string]any)
		if agent["name"] == "cursor-one" && agent["unconsumed"] == float64(0) {
			sawCursorConsumed = true
		}
	}
	if !sawCursorConsumed {
		t.Fatalf("expected consumed inbox count, got %+v", status)
	}
}

func TestMCPFixAndVerifyFinding(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := openTask(e, []string{"MCP Findings"}, time.Date(2026, 6, 12, 16, 35, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		finding, err := addFinding(e, []string{"needs fix", "--by", "reviewer"}, time.Date(2026, 6, 12, 16, 36, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		input := mcpTestFrames(
			mcpToolCallLine(1, "fix_finding", map[string]any{"finding": finding.Path, "evidence": "patched", "by": "implementer"}),
			mcpToolCallLine(2, "verify_finding", map[string]any{"finding": finding.Path, "evidence": "checked", "by": "reviewer"}),
		)
		return Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run mcp code=%d stderr=%s", code, errOut.String())
	}
	responses := decodeMCPTestResponses(t, out.String())
	verified := decodeMCPToolText(t, responses[1])
	if got := verified["by"]; got != "reviewer" {
		t.Fatalf("expected reviewer verification, got %+v", verified)
	}
}

func TestMCPRunActivityAndRunOnce(t *testing.T) {
	var out, errOut bytes.Buffer
	code := withTempProcessEnv(t, func(home, cwd string) int {
		e := env{cwd: cwd, home: home, trustPath: filepath.Join(home, ".agents", "trust.json")}
		if _, err := trustWorkspace(e); err != nil {
			t.Fatal(err)
		}
		task, err := openTask(e, []string{"MCP Runs"}, time.Date(2026, 6, 12, 16, 40, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		runDir := filepath.Join(cwd, ".agents", task.Path, "runs")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := appendRunActivityRecord(filepath.Join(runDir, "run-1.jsonl"), runActivityRecord{Event: "message", Time: "2026-06-12T16:41:00Z", RunID: "run-1", Text: "hello from run"}); err != nil {
			t.Fatal(err)
		}
		input := mcpTestFrames(
			mcpToolCallLine(1, "recent_runs", map[string]any{}),
			mcpToolCallLine(2, "watch_activity", map[string]any{}),
			mcpToolCallLine(3, "run_once", map[string]any{}),
		)
		return Run([]string{"mcp"}, strings.NewReader(input), &out, &errOut)
	})
	if code != 0 {
		t.Fatalf("Run mcp code=%d stderr=%s", code, errOut.String())
	}
	responses := decodeMCPTestResponses(t, out.String())
	recent := decodeMCPToolText(t, responses[0])
	if records := recent["records"].([]any); len(records) != 1 || records[0].(map[string]any)["text"] != "hello from run" {
		t.Fatalf("unexpected run activity: %+v", recent)
	}
	runOnce := decodeMCPToolText(t, responses[2])
	if got := runOnce["exit_code"]; got != float64(0) {
		t.Fatalf("expected run_once wrapper to return exit code 0, got %+v", runOnce)
	}
	if !strings.Contains(runOnce["stdout"].(string), "agent: not configured for implementer") {
		t.Fatalf("run_once should wrap existing run output, got %+v", runOnce)
	}
}

func mcpToolCallLine(id int, name string, arguments map[string]any) string {
	data, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func mcpTestFrames(messages ...string) string {
	var b strings.Builder
	for _, message := range messages {
		fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", len([]byte(message)), message)
	}
	return b.String()
}

func mcpTestLines(messages ...string) string {
	return strings.Join(messages, "\n") + "\n"
}

func decodeMCPTestResponses(t *testing.T, output string) []map[string]any {
	t.Helper()
	var responses []map[string]any
	reader := bufio.NewReader(strings.NewReader(output))
	for {
		message, _, err := readMCPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("MCP response frame should decode: %v\n%s", err, output)
		}
		var response map[string]any
		if err := json.Unmarshal(message, &response); err != nil {
			t.Fatalf("MCP response should decode: %v\n%s", err, string(message))
		}
		responses = append(responses, response)
	}
	return responses
}

func assertMCPTestResponseFraming(t *testing.T, output, wantFraming string) {
	t.Helper()
	reader := bufio.NewReader(strings.NewReader(output))
	count := 0
	for {
		_, framing, err := readMCPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("MCP response frame should decode: %v\n%s", err, output)
		}
		if framing != wantFraming {
			t.Fatalf("expected %s response framing, got %s in %q", wantFraming, framing, output)
		}
		count++
	}
	if count == 0 {
		t.Fatalf("expected at least one MCP response frame in %q", output)
	}
}

func assertMCPToolsListResponse(t *testing.T, response map[string]any) {
	t.Helper()
	tools := response["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"status", "run_once", "recent_runs", "watch_activity", "add_handoff", "add_finding", "fix_finding", "verify_finding", "add_decision", "archive"} {
		if !names[want] {
			t.Fatalf("tools/list missing %s: %+v", want, names)
		}
	}
}

func decodeMCPToolText(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	result := response["result"].(map[string]any)
	content := result["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("MCP tool text should decode: %v\n%s", err, text)
	}
	return payload
}

func withTempProcessEnv(t *testing.T, fn func(home, cwd string) int) int {
	t.Helper()
	origHome := os.Getenv("AGENTS_HOME")
	origNoBanner := os.Getenv("AGENTS_NO_BANNER")
	origPWD, _ := os.Getwd()
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origPWD)
		_ = os.Setenv("AGENTS_HOME", origHome)
		_ = os.Setenv("AGENTS_NO_BANNER", origNoBanner)
	})
	if err := os.Setenv("AGENTS_HOME", dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	return fn(dir, repo)
}

func writeDemoActiveTask(t *testing.T, cwd string) {
	t.Helper()
	taskDir := filepath.Join(cwd, ".agents", "tasks", "2026-06-04-001-demo--demo-1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".agents", "active"), []byte("tasks/2026-06-04-001-demo--demo-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := "# Demo Task\n\nstatus: active\n\nA demo task.\n"
	if err := os.WriteFile(filepath.Join(taskDir, "task.md"), []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeGitConfig(t *testing.T, repo, originURL string) {
	t.Helper()
	config := fmt.Sprintf("[remote \"origin\"]\n\turl = %s\n", originURL)
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
}
