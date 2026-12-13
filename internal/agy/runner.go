package agy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Scluzlep/agy-mcp/internal/config"
)

var (
	validModes = map[string]bool{
		"":             true,
		"plan":         true,
		"accept-edits": true,
		"auto":         true,
	}
	validEfforts = map[string]bool{
		"":       true,
		"none":   true,
		"low":    true,
		"medium": true,
		"high":   true,
		"xhigh":  true,
		"max":    true,
	}
)

// RunRequest describes an agy -p invocation.
type RunRequest struct {
	Prompt               string   `json:"prompt"`
	Workdir              string   `json:"workdir,omitempty"`
	Project              string   `json:"project,omitempty"`
	NewProject           bool     `json:"new_project,omitempty"`
	RemoteAgent          bool     `json:"remote_agent,omitempty"`
	ConversationID       string   `json:"conversation_id,omitempty"`
	ContinueLast         bool     `json:"continue_last,omitempty"`
	Model                string   `json:"model,omitempty"`
	Effort               string   `json:"effort,omitempty"`
	Agent                string   `json:"agent,omitempty"`
	Mode                 string   `json:"mode,omitempty"`
	Sandbox              bool     `json:"sandbox,omitempty"`
	Turbo                bool     `json:"turbo,omitempty"`
	DisableSlashCommands bool     `json:"disable_slash_commands,omitempty"`
	JSONSchema           string   `json:"json_schema,omitempty"`
	AddDirs              []string `json:"add_dirs,omitempty"`
	TimeoutSec           int      `json:"timeout_sec,omitempty"`
	SyncWaitSec          *int     `json:"sync_wait_sec,omitempty"`
	Async                bool     `json:"async,omitempty"`
}

// TaskStatus captures the state and output of an agy_run task.
type TaskStatus struct {
	TaskID         string   `json:"task_id"`
	Status         string   `json:"status"` // running | completed | failed | timed_out | canceled
	Actor          string   `json:"actor"`
	Workdir        string   `json:"workdir"`
	Project        string   `json:"project,omitempty"`
	Mode           string   `json:"mode,omitempty"`
	Turbo          bool     `json:"turbo"`
	Model          string   `json:"model,omitempty"`
	PID            int      `json:"pid,omitempty"`
	StartedAt      string   `json:"started_at"`
	FinishedAt     string   `json:"finished_at,omitempty"`
	DurationMs     int64    `json:"duration_ms"`
	ExitCode       int      `json:"exit_code"`
	ConversationID string   `json:"conversation_id,omitempty"`
	ResultText     string   `json:"result_text,omitempty"`
	Stdout         string   `json:"stdout,omitempty"`
	Stderr         string   `json:"stderr,omitempty"`
	Truncated      bool     `json:"truncated,omitempty"`
	Error          string   `json:"error,omitempty"`
	Args           []string `json:"args,omitempty"`
}

type managedTask struct {
	mu       sync.RWMutex
	snapshot TaskStatus
	cancel   context.CancelFunc
	done     chan struct{}
	pid      int
}

// Manager orchestrates agy CLI execution with bounded concurrency and hybrid sync/async tracking.
type Manager struct {
	cfg     config.Config
	rootCtx context.Context
	sem     chan struct{}

	// Hookable command factory for testing.
	execCmd func(ctx context.Context, bin string, args []string) *exec.Cmd

	mu    sync.RWMutex
	tasks map[string]*managedTask
	order []string
}

// NewManager creates an agy CLI Manager tied to rootCtx for background task lifetime.
func NewManager(rootCtx context.Context, cfg config.Config) *Manager {
	if rootCtx == nil {
		rootCtx = context.Background()
	}
	maxConc := cfg.MaxConcurrent
	if maxConc <= 0 {
		maxConc = 3
	}
	return &Manager{
		cfg:     cfg,
		rootCtx: rootCtx,
		sem:     make(chan struct{}, maxConc),
		execCmd: func(ctx context.Context, bin string, args []string) *exec.Cmd {
			return exec.CommandContext(ctx, bin, args...)
		},
		tasks:   make(map[string]*managedTask),
	}
}

// ResolveBin locates the agy CLI executable.
func (m *Manager) ResolveBin() (string, error) {
	bin := strings.TrimSpace(m.cfg.AgyBin)
	if bin == "" {
		bin = "agy"
	}
	if strings.ContainsAny(bin, `/\`) {
		if info, err := os.Stat(bin); err == nil && !info.IsDir() {
			return bin, nil
		}
		if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(bin), ".exe") {
			if info, err := os.Stat(bin + ".exe"); err == nil && !info.IsDir() {
				return bin + ".exe", nil
			}
		}
		return "", fmt.Errorf("agy binary not found at %q", bin)
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p, nil
	}

	var candidates []string
	if runtime.GOOS == "windows" {
		if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
			candidates = append(candidates, filepath.Join(localApp, "agy", "bin", "agy.exe"))
		}
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(home, "AppData", "Local", "agy", "bin", "agy.exe"))
		}
	} else {
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates,
				filepath.Join(home, ".local", "bin", "agy"),
				"/usr/local/bin/agy",
			)
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("agy CLI binary %q not found in PATH or default install location", bin)
}

// ValidateDir resolves dir (or falls back to DefaultWorkdir / cwd), ensures it exists,
// and enforces AGY_ALLOWED_DIRS containment if configured.
func (m *Manager) ValidateDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = strings.TrimSpace(m.cfg.DefaultWorkdir)
	}
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve cwd: %w", err)
		}
		dir = cwd
	}

	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve directory %q: %w", dir, err)
	}
	abs = filepath.Clean(abs)

	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("directory %q: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", abs)
	}

	if len(m.cfg.AllowedDirs) > 0 {
		allowed := false
		for _, root := range m.cfg.AllowedDirs {
			if isPathWithin(abs, root) {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", fmt.Errorf("directory %q is outside AGY_ALLOWED_DIRS", abs)
		}
	}
	return abs, nil
}

// BuildRunArgs validates RunRequest and produces the exact agy CLI argument list.
func (m *Manager) BuildRunArgs(req RunRequest, resolvedAddDirs []string, timeout time.Duration) ([]string, string, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, "", fmt.Errorf("prompt must not be empty")
	}

	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = m.cfg.DefaultMode
	}
	if !validModes[mode] {
		return nil, "", fmt.Errorf("invalid mode %q: must be plan, accept-edits, or auto", mode)
	}

	effort := strings.TrimSpace(req.Effort)
	if effort == "" {
		effort = m.cfg.DefaultEffort
	}
	if !validEfforts[effort] {
		return nil, "", fmt.Errorf("invalid effort %q: must be none, low, medium, high, xhigh, or max", effort)
	}

	if req.Turbo && !m.cfg.AllowTurbo {
		return nil, "", fmt.Errorf("turbo mode (--dangerously-skip-permissions) is disabled by AGY_ALLOW_TURBO=false")
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = m.cfg.DefaultModel
	}

	if err := validateSafeArg("project", req.Project); err != nil {
		return nil, "", err
	}
	if err := validateSafeArg("conversation_id", req.ConversationID); err != nil {
		return nil, "", err
	}
	if err := validateSafeArg("model", model); err != nil {
		return nil, "", err
	}
	if err := validateSafeArg("agent", req.Agent); err != nil {
		return nil, "", err
	}
	if err := validateSafeArg("json_schema", req.JSONSchema); err != nil {
		return nil, "", err
	}

	args := []string{
		"-p", prompt,
		"--output-format", "json",
	}
	if mode != "" {
		args = append(args, "--mode", mode)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if strings.TrimSpace(req.Agent) != "" {
		args = append(args, "--agent", strings.TrimSpace(req.Agent))
	}
	if req.NewProject {
		args = append(args, "--new-project")
	} else if strings.TrimSpace(req.Project) != "" {
		args = append(args, "--project", strings.TrimSpace(req.Project))
	}
	if req.RemoteAgent {
		args = append(args, "--remote-agent")
	}
	if strings.TrimSpace(req.ConversationID) != "" {
		args = append(args, "--conversation", strings.TrimSpace(req.ConversationID))
	} else if req.ContinueLast {
		args = append(args, "-c")
	}
	for _, d := range resolvedAddDirs {
		args = append(args, "--add-dir", d)
	}
	if req.Sandbox {
		args = append(args, "--sandbox")
	}
	if req.DisableSlashCommands {
		args = append(args, "--disable-slash-commands")
	}
	if strings.TrimSpace(req.JSONSchema) != "" {
		args = append(args, "--json-schema", strings.TrimSpace(req.JSONSchema))
	}
	if timeout > 0 {
		args = append(args, "--print-timeout", fmt.Sprintf("%ds", int(timeout.Seconds())))
	}
	if req.Turbo {
		args = append(args, "--dangerously-skip-permissions")
	}

	return args, mode, nil
}

// Start launches an agy -p task, waits up to syncWait (or 0 if req.Async), and returns a TaskStatus snapshot.
func (m *Manager) Start(ctx context.Context, actor string, req RunRequest) (TaskStatus, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return TaskStatus{}, err
	}
	workdir, err := m.ValidateDir(req.Workdir)
	if err != nil {
		return TaskStatus{}, err
	}

	var resolvedAddDirs []string
	for _, ad := range req.AddDirs {
		if strings.TrimSpace(ad) == "" {
			continue
		}
		vd, err := m.ValidateDir(ad)
		if err != nil {
			return TaskStatus{}, fmt.Errorf("add_dir: %w", err)
		}
		resolvedAddDirs = append(resolvedAddDirs, vd)
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = m.cfg.DefaultTimeoutSec
	}
	if m.cfg.MaxTimeoutSec > 0 && timeoutSec > m.cfg.MaxTimeoutSec {
		timeoutSec = m.cfg.MaxTimeoutSec
	}
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	timeout := time.Duration(timeoutSec) * time.Second

	args, effectiveMode, err := m.BuildRunArgs(req, resolvedAddDirs, timeout)
	if err != nil {
		return TaskStatus{}, err
	}

	// Acquire concurrency slot (respect caller ctx if queue is full).
	select {
	case m.sem <- struct{}{}:
	case <-ctx.Done():
		return TaskStatus{}, ctx.Err()
	}

	taskID := newTaskID()
	taskCtx, cancel := context.WithTimeout(m.rootCtx, timeout)
	now := time.Now().UTC()

	mt := &managedTask{
		snapshot: TaskStatus{
			TaskID:    taskID,
			Status:    "running",
			Actor:     actor,
			Workdir:   workdir,
			Project:   strings.TrimSpace(req.Project),
			Mode:      effectiveMode,
			Turbo:     req.Turbo,
			Model:     strings.TrimSpace(req.Model),
			StartedAt: now.Format(time.RFC3339),
			Args:      redactedArgs(args),
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}

	m.storeTask(mt)

	cmd := m.execCmd(taskCtx, bin, args)
	cmd.Dir = workdir
	hideWindow(cmd)
	m.applyProxyEnv(cmd)

	maxBytes := m.cfg.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = 131072
	}
	stdoutBuf := &boundedBuffer{limit: maxBytes}
	stderrBuf := &boundedBuffer{limit: maxBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		<-m.sem
		cancel()
		mt.mu.Lock()
		mt.snapshot.Status = "failed"
		mt.snapshot.ExitCode = -1
		mt.snapshot.Error = err.Error()
		mt.snapshot.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		mt.snapshot.DurationMs = time.Since(now).Milliseconds()
		snap := mt.snapshot
		mt.mu.Unlock()
		close(mt.done)
		return snap, nil
	}

	if cmd.Process != nil {
		mt.mu.Lock()
		mt.pid = cmd.Process.Pid
		mt.snapshot.PID = cmd.Process.Pid
		mt.mu.Unlock()
	}

	go func() {
		defer func() {
			<-m.sem
			cancel()
			close(mt.done)
		}()

		waitErr := cmd.Wait()
		finished := time.Now().UTC()

		mt.mu.Lock()
		defer mt.mu.Unlock()

		mt.snapshot.FinishedAt = finished.Format(time.RFC3339)
		mt.snapshot.DurationMs = finished.Sub(now).Milliseconds()
		mt.snapshot.Stdout = stdoutBuf.String()
		mt.snapshot.Stderr = stderrBuf.String()
		mt.snapshot.Truncated = stdoutBuf.Truncated() || stderrBuf.Truncated()

		convID, resText := parseAgyJSONOutput(mt.snapshot.Stdout)
		if convID != "" {
			mt.snapshot.ConversationID = convID
		}
		mt.snapshot.ResultText = resText

		switch {
		case mt.snapshot.Status == "canceled":
			mt.snapshot.ExitCode = -1
		case errors.Is(taskCtx.Err(), context.DeadlineExceeded):
			mt.snapshot.Status = "timed_out"
			mt.snapshot.ExitCode = -1
			mt.snapshot.Error = fmt.Sprintf("task timed out after %s", timeout)
		case errors.Is(taskCtx.Err(), context.Canceled):
			mt.snapshot.Status = "canceled"
			mt.snapshot.ExitCode = -1
			mt.snapshot.Error = "task canceled"
		case waitErr != nil:
			mt.snapshot.Status = "failed"
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				mt.snapshot.ExitCode = exitErr.ExitCode()
			} else {
				mt.snapshot.ExitCode = -1
			}
			mt.snapshot.Error = waitErr.Error()
		default:
			mt.snapshot.Status = "completed"
			mt.snapshot.ExitCode = 0
		}
	}()

	syncWait := time.Duration(m.cfg.DefaultSyncWaitSec) * time.Second
	if req.Async {
		syncWait = 0
	} else if req.SyncWaitSec != nil {
		sec := *req.SyncWaitSec
		if sec < 0 {
			sec = 0
		}
		if sec > 90 {
			sec = 90
		}
		syncWait = time.Duration(sec) * time.Second
	}

	if syncWait > 0 {
		timer := time.NewTimer(syncWait)
		defer timer.Stop()
		select {
		case <-mt.done:
		case <-timer.C:
		case <-ctx.Done():
		}
	}

	return m.snapshot(mt), nil
}

// GetTask retrieves a single task's snapshot.
func (m *Manager) GetTask(taskID string) (TaskStatus, bool) {
	m.mu.RLock()
	mt, ok := m.tasks[taskID]
	m.mu.RUnlock()
	if !ok {
		return TaskStatus{}, false
	}
	return m.snapshot(mt), true
}

// ListTasks returns recent tasks ordered newest first.
func (m *Manager) ListTasks() []TaskStatus {
	m.mu.RLock()
	out := make([]TaskStatus, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if mt, ok := m.tasks[m.order[i]]; ok {
			out = append(out, m.snapshot(mt))
		}
	}
	m.mu.RUnlock()
	return out
}

// Cancel stops a running task cleanly.
func (m *Manager) Cancel(taskID string) (TaskStatus, error) {
	m.mu.RLock()
	mt, ok := m.tasks[taskID]
	m.mu.RUnlock()
	if !ok {
		return TaskStatus{}, fmt.Errorf("task %q not found", taskID)
	}

	mt.mu.Lock()
	if mt.snapshot.Status != "running" {
		snap := mt.snapshot
		mt.mu.Unlock()
		return snap, nil
	}
	mt.snapshot.Status = "canceled"
	mt.snapshot.Error = "canceled by operator"
	pid := mt.pid
	cancel := mt.cancel
	mt.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if pid > 0 {
		_ = killProcessTree(pid)
	}

	select {
	case <-mt.done:
	case <-time.After(3 * time.Second):
	}
	return m.snapshot(mt), nil
}

// CancelAllRunning cancels every currently running managed task and returns count canceled.
func (m *Manager) CancelAllRunning() int {
	m.mu.RLock()
	var ids []string
	for id, mt := range m.tasks {
		mt.mu.RLock()
		if mt.snapshot.Status == "running" {
			ids = append(ids, id)
		}
		mt.mu.RUnlock()
	}
	m.mu.RUnlock()

	sort.Strings(ids)
	count := 0
	for _, id := range ids {
		if _, err := m.Cancel(id); err == nil {
			count++
		}
	}
	return count
}

func (m *Manager) storeTask(mt *managedTask) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks[mt.snapshot.TaskID] = mt
	m.order = append(m.order, mt.snapshot.TaskID)

	retention := m.cfg.TaskRetention
	if retention <= 0 {
		retention = 100
	}
	if len(m.order) > retention {
		keep := make([]string, 0, len(m.order))
		removed := 0
		needRemove := len(m.order) - retention
		for _, id := range m.order {
			if removed < needRemove {
				if existing, ok := m.tasks[id]; ok {
					existing.mu.RLock()
					running := existing.snapshot.Status == "running"
					existing.mu.RUnlock()
					if !running {
						delete(m.tasks, id)
						removed++
						continue
					}
				}
			}
			keep = append(keep, id)
		}
		m.order = keep
	}
}

func (m *Manager) snapshot(mt *managedTask) TaskStatus {
	mt.mu.RLock()
	defer mt.mu.RUnlock()
	s := mt.snapshot
	if s.Status == "running" {
		if t, err := time.Parse(time.RFC3339, s.StartedAt); err == nil {
			s.DurationMs = time.Since(t).Milliseconds()
		}
	}
	return s
}

func (m *Manager) applyProxyEnv(cmd *exec.Cmd) {
	proxy := strings.TrimSpace(m.cfg.AgyProxy)
	if proxy == "" || cmd == nil {
		return
	}
	noProxy := strings.TrimSpace(m.cfg.AgyNoProxy)
	if noProxy == "" {
		noProxy = "localhost,127.0.0.1,::1"
	}
	base := cmd.Env
	if len(base) == 0 {
		base = os.Environ()
	}
	overrides := map[string]string{
		"HTTP_PROXY":  proxy,
		"HTTPS_PROXY": proxy,
		"ALL_PROXY":   proxy,
		"NO_PROXY":    noProxy,
		"http_proxy":  proxy,
		"https_proxy": proxy,
		"all_proxy":   proxy,
		"no_proxy":    noProxy,
	}
	cmd.Env = mergeEnv(base, overrides)
}

func mergeEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, drop := overrides[k]; drop {
				continue
			}
			// On Windows, env keys are case-insensitive; prevent duplicate mixed-case keys.
			if runtime.GOOS == "windows" {
				matched := false
				for okKey := range overrides {
					if strings.EqualFold(k, okKey) {
						matched = true
						break
					}
				}
				if matched {
					continue
				}
			}
		}
		out = append(out, entry)
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		if runtime.GOOS == "windows" && k != strings.ToUpper(k) {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+overrides[k])
	}
	return out
}

func isPathWithin(target, root string) bool {
	targetClean := filepath.Clean(target)
	rootClean := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		targetClean = strings.ToLower(targetClean)
		rootClean = strings.ToLower(rootClean)
	}
	if targetClean == rootClean {
		return true
	}
	sep := string(os.PathSeparator)
	if !strings.HasSuffix(rootClean, sep) {
		rootClean += sep
	}
	return strings.HasPrefix(targetClean, rootClean)
}

func validateSafeArg(name, val string) error {
	val = strings.TrimSpace(val)
	if val == "" {
		return nil
	}
	if strings.HasPrefix(val, "-") {
		return fmt.Errorf("invalid %s %q: must not start with '-'", name, val)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid %s: contains control characters", name)
		}
	}
	return nil
}

func redactedArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i < len(out)-1; i++ {
		if out[i] == "-p" && len(out[i+1]) > 120 {
			out[i+1] = out[i+1][:120] + "..."
		}
	}
	return out
}

func newTaskID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "agy-" + hex.EncodeToString(b[:])
}

func parseAgyJSONOutput(raw string) (conversationID string, resultText string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return "", trimmed
	}
	for _, k := range []string{"conversation_id", "conversationId", "session_id", "sessionId"} {
		if v, ok := obj[k].(string); ok && v != "" {
			conversationID = v
			break
		}
	}
	for _, k := range []string{"response", "result", "text", "output", "message", "content"} {
		if v, ok := obj[k].(string); ok && v != "" {
			resultText = v
			break
		}
	}
	if resultText == "" {
		resultText = trimmed
	}
	return conversationID, resultText
}

type boundedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	origLen := len(p)
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return origLen, nil
	}
	_, _ = b.buf.Write(p)
	return origLen, nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *boundedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

var _ io.Writer = (*boundedBuffer)(nil)
