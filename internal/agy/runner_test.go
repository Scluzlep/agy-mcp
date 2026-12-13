package agy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Scluzlep/agy-mcp/internal/config"
)

func TestBuildRunArgsAndTurboGate(t *testing.T) {
	mgr := NewManager(context.Background(), config.Config{
		AllowTurbo:  true,
		DefaultMode: "plan",
	})

	args, mode, err := mgr.BuildRunArgs(RunRequest{
		Prompt:               "Inspect repo",
		Project:              "demo-proj",
		NewProject:           true,
		RemoteAgent:          true,
		Model:                "gemini-4-neon-medium",
		Effort:               "medium",
		ContinueLast:         true,
		Sandbox:              true,
		DisableSlashCommands: true,
		JSONSchema:           `{"type":"object"}`,
		Turbo:                true,
	}, []string{"/tmp/extra"}, 120*time.Second)
	if err != nil {
		t.Fatalf("BuildRunArgs failed: %v", err)
	}
	if mode != "plan" {
		t.Fatalf("expected mode plan, got %q", mode)
	}
	for _, want := range []string{
		"-p", "Inspect repo",
		"--output-format", "json",
		"--mode", "plan",
		"--new-project",
		"--remote-agent",
		"-c",
		"--add-dir", "/tmp/extra",
		"--sandbox",
		"--disable-slash-commands",
		"--json-schema", `{"type":"object"}`,
		"--print-timeout", "120s",
		"--dangerously-skip-permissions",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing arg %q in %v", want, args)
		}
	}

	mgrNoTurbo := NewManager(context.Background(), config.Config{AllowTurbo: false})
	if _, _, err := mgrNoTurbo.BuildRunArgs(RunRequest{Prompt: "hi", Turbo: true}, nil, 10*time.Second); err == nil {
		t.Fatalf("expected turbo rejection when AGY_ALLOW_TURBO=false")
	}

	if _, _, err := mgr.BuildRunArgs(RunRequest{Prompt: "hi", Mode: "invalid-mode"}, nil, 10*time.Second); err == nil {
		t.Fatalf("expected invalid mode error")
	}
}

func TestValidateDirAllowedContainment(t *testing.T) {
	root := t.TempDir()
	allowedSub := filepath.Join(root, "allowed", "sub")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(allowedSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(context.Background(), config.Config{
		AllowedDirs: []string{filepath.Join(root, "allowed")},
	})

	got, err := mgr.ValidateDir(allowedSub)
	if err != nil || got != allowedSub {
		t.Fatalf("expected allowedSub %q, got %q err=%v", allowedSub, got, err)
	}

	if _, err := mgr.ValidateDir(outside); err == nil {
		t.Fatalf("expected outside dir to be rejected")
	}
	if _, err := mgr.ValidateDir(filepath.Join(root, "allowed", "..", "outside")); err == nil {
		t.Fatalf("expected traversal outside allowed dir to be rejected")
	}
}

// TestHelperProcess is invoked as a subprocess by TestHybridSyncAsyncAndCancel.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	mode := os.Getenv("HELPER_MODE")
	switch mode {
	case "fast":
		_, _ = os.Stdout.WriteString(`{"conversation_id":"conv-123","response":"hello from agy"}`)
		os.Exit(0)
	case "slow":
		time.Sleep(5 * time.Second)
		_, _ = os.Stdout.WriteString(`{"conversation_id":"conv-slow","response":"done"}`)
		os.Exit(0)
	}
	os.Exit(0)
}

func TestHybridSyncAsyncAndCancel(t *testing.T) {
	workDir := t.TempDir()
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(context.Background(), config.Config{
		AgyBin:             selfExe,
		DefaultWorkdir:     workDir,
		AllowTurbo:         true,
		DefaultTimeoutSec:  15,
		MaxTimeoutSec:      30,
		DefaultSyncWaitSec: 5,
		MaxConcurrent:      2,
	})

	helperMode := "fast"
	mgr.execCmd = func(ctx context.Context, bin string, _ []string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, bin, "-test.run=TestHelperProcess")
		cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE="+helperMode)
		return cmd
	}

	fastRes, err := mgr.Start(context.Background(), "tester", RunRequest{Prompt: "fast"})
	if err != nil {
		t.Fatalf("fast Start failed: %v", err)
	}
	if fastRes.Status != "completed" || fastRes.ConversationID != "conv-123" || fastRes.ResultText != "hello from agy" {
		t.Fatalf("unexpected fast result: %+v", fastRes)
	}

	helperMode = "slow"
	zero := 0
	slowRes, err := mgr.Start(context.Background(), "tester", RunRequest{Prompt: "slow", SyncWaitSec: &zero})
	if err != nil {
		t.Fatalf("slow Start failed: %v", err)
	}
	if slowRes.Status != "running" || slowRes.TaskID == "" {
		t.Fatalf("expected running background task, got: %+v", slowRes)
	}

	canceled, err := mgr.Cancel(slowRes.TaskID)
	if err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	if canceled.Status != "canceled" {
		t.Fatalf("expected status canceled, got %q", canceled.Status)
	}
}

func TestApplyProxyEnv(t *testing.T) {
	mgr := NewManager(context.Background(), config.Config{
		AgyProxy:   "http://127.0.0.1:7897",
		AgyNoProxy: "localhost,127.0.0.1",
	})
	cmd := exec.Command("echo", "ok")
	mgr.applyProxyEnv(cmd)

	foundHTTPS := false
	foundNoProxy := false
	for _, entry := range cmd.Env {
		if entry == "HTTPS_PROXY=http://127.0.0.1:7897" {
			foundHTTPS = true
		}
		if entry == "NO_PROXY=localhost,127.0.0.1" {
			foundNoProxy = true
		}
	}
	if !foundHTTPS || !foundNoProxy {
		t.Fatalf("expected HTTPS_PROXY and NO_PROXY in cmd.Env, got: %v", cmd.Env)
	}
}
