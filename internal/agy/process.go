package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ProcessInfo describes a running agy CLI OS process.
type ProcessInfo struct {
	PID         int    `json:"pid"`
	Name        string `json:"name"`
	CommandLine string `json:"command_line,omitempty"`
}

// CLIConfigSummary summarizes local agy CLI installation and daemon status.
type CLIConfigSummary struct {
	Installed           bool          `json:"installed"`
	BinPath             string        `json:"bin_path,omitempty"`
	Version             string        `json:"version,omitempty"`
	ConfigDirExists     bool          `json:"config_dir_exists"`
	RemoteControlStatus string        `json:"remote_control_status"`
	RemoteControlOutput string        `json:"remote_control_output,omitempty"`
	RunningProcesses    []ProcessInfo `json:"running_processes"`
	ActiveManagedTasks  int           `json:"active_managed_tasks"`
	AllowTurbo          bool          `json:"allow_turbo"`
	AllowedDirs         []string      `json:"allowed_dirs,omitempty"`
	Error               string        `json:"error,omitempty"`
}

// ControlRequest requests start/stop/restart/status on agy CLI processes or remote-control daemon.
type ControlRequest struct {
	Action string `json:"action"`           // status | start | stop | restart
	Target string `json:"target,omitempty"` // remote-control | tasks | all | pid
	PID    int    `json:"pid,omitempty"`
}

// ControlResult reports the outcome of CLIControl.
type ControlResult struct {
	Action               string           `json:"action"`
	Target               string           `json:"target"`
	Success              bool             `json:"success"`
	CanceledManagedTasks int              `json:"canceled_managed_tasks,omitempty"`
	KilledPIDs           []int            `json:"killed_pids,omitempty"`
	Output               string           `json:"output,omitempty"`
	Error                string           `json:"error,omitempty"`
	StatusAfter          CLIConfigSummary `json:"status_after"`
}

// SimpleOutput captures quick helper subcommand results (conversations/models/agents).
type SimpleOutput struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// CLIStatus inspects agy CLI binary, version, remote-control daemon, running processes, and managed tasks.
func (m *Manager) CLIStatus(ctx context.Context) CLIConfigSummary {
	summary := CLIConfigSummary{
		AllowTurbo:  m.cfg.AllowTurbo,
		AllowedDirs: m.cfg.AllowedDirs,
	}

	for _, t := range m.ListTasks() {
		if t.Status == "running" {
			summary.ActiveManagedTasks++
		}
	}

	if home, err := os.UserHomeDir(); err == nil {
		if info, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli")); err == nil && info.IsDir() {
			summary.ConfigDirExists = true
		}
	}

	procs, _ := listAgyProcesses(ctx)
	summary.RunningProcesses = procs

	bin, err := m.ResolveBin()
	if err != nil {
		summary.Installed = false
		summary.RemoteControlStatus = "unknown"
		summary.Error = err.Error()
		return summary
	}
	summary.Installed = true
	summary.BinPath = bin

	verRes := m.runSimple(ctx, bin, "", 8*time.Second, "--version")
	if verRes.ExitCode == 0 {
		summary.Version = strings.TrimSpace(verRes.Stdout)
	}

	rcRes := m.runSimple(ctx, bin, "", 10*time.Second, "remote-control", "status")
	rcCombined := strings.TrimSpace(strings.TrimSpace(rcRes.Stdout) + "\n" + strings.TrimSpace(rcRes.Stderr))
	rcCombined = strings.TrimSpace(rcCombined)
	summary.RemoteControlOutput = rcCombined

	lower := strings.ToLower(rcCombined)
	switch {
	case rcRes.ExitCode == 0 && (strings.Contains(lower, "running") || strings.Contains(lower, "active") || strings.Contains(lower, "connected")):
		summary.RemoteControlStatus = "running"
	case strings.Contains(lower, "not running") || strings.Contains(lower, "stopped") || strings.Contains(lower, "not registered") || strings.Contains(lower, "inactive"):
		summary.RemoteControlStatus = "stopped"
	case rcRes.ExitCode == 0:
		summary.RemoteControlStatus = "ok"
	default:
		summary.RemoteControlStatus = "stopped"
	}

	return summary
}

// CLIControl inspects, starts, stops, or restarts agy CLI remote-control daemon, managed tasks, or agy processes.
func (m *Manager) CLIControl(ctx context.Context, req ControlRequest) (ControlResult, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "status", "start", "stop", "restart":
	default:
		return ControlResult{}, fmt.Errorf("invalid action %q: must be status, start, stop, or restart", req.Action)
	}

	target := strings.ToLower(strings.TrimSpace(req.Target))
	if target == "" {
		if action == "start" || action == "restart" {
			target = "remote-control"
		} else {
			target = "remote-control"
		}
	}
	switch target {
	case "remote-control", "tasks", "all", "pid":
	default:
		return ControlResult{}, fmt.Errorf("invalid target %q: must be remote-control, tasks, all, or pid", req.Target)
	}

	res := ControlResult{
		Action:  action,
		Target:  target,
		Success: true,
	}

	if action == "status" {
		res.StatusAfter = m.CLIStatus(ctx)
		return res, nil
	}

	bin, binErr := m.ResolveBin()

	if target == "tasks" {
		if action != "stop" {
			return ControlResult{}, fmt.Errorf("target %q only supports action=stop", target)
		}
		res.CanceledManagedTasks = m.CancelAllRunning()
		res.Output = fmt.Sprintf("canceled %d active managed task(s)", res.CanceledManagedTasks)
		res.StatusAfter = m.CLIStatus(ctx)
		return res, nil
	}

	if target == "pid" {
		if action != "stop" {
			return ControlResult{}, fmt.Errorf("target %q only supports action=stop", target)
		}
		if req.PID <= 0 {
			return ControlResult{}, fmt.Errorf("pid must be > 0 when target=pid")
		}
		procs, err := listAgyProcesses(ctx)
		if err != nil {
			return ControlResult{}, fmt.Errorf("enumerate agy processes: %w", err)
		}
		found := false
		for _, p := range procs {
			if p.PID == req.PID {
				found = true
				break
			}
		}
		if !found {
			return ControlResult{}, fmt.Errorf("pid %d is not a running agy CLI process", req.PID)
		}
		if err := killProcessTree(req.PID); err != nil {
			res.Success = false
			res.Error = err.Error()
		} else {
			res.KilledPIDs = []int{req.PID}
			res.Output = fmt.Sprintf("terminated agy process %d", req.PID)
		}
		res.StatusAfter = m.CLIStatus(ctx)
		return res, nil
	}

	if target == "all" {
		if action != "stop" {
			return ControlResult{}, fmt.Errorf("target %q only supports action=stop", target)
		}
		res.CanceledManagedTasks = m.CancelAllRunning()
		var msgs []string
		msgs = append(msgs, fmt.Sprintf("canceled %d managed task(s)", res.CanceledManagedTasks))
		if binErr == nil {
			rcStop := m.runSimple(ctx, bin, "", 12*time.Second, "remote-control", "stop")
			if txt := strings.TrimSpace(rcStop.Stdout + " " + rcStop.Stderr); txt != "" {
				msgs = append(msgs, "remote-control stop: "+txt)
			}
		}
		procs, _ := listAgyProcesses(ctx)
		for _, p := range procs {
			if err := killProcessTree(p.PID); err == nil {
				res.KilledPIDs = append(res.KilledPIDs, p.PID)
			}
		}
		msgs = append(msgs, fmt.Sprintf("killed %d agy CLI process(es)", len(res.KilledPIDs)))
		res.Output = strings.Join(msgs, "; ")
		res.StatusAfter = m.CLIStatus(ctx)
		return res, nil
	}

	// target == "remote-control"
	if binErr != nil {
		return ControlResult{}, binErr
	}

	runSub := func(sub string) SimpleOutput {
		return m.runSimple(ctx, bin, "", 15*time.Second, "remote-control", sub)
	}

	switch action {
	case "start":
		out := runSub("start")
		res.Output = strings.TrimSpace(out.Stdout + "\n" + out.Stderr)
		if out.ExitCode != 0 {
			res.Success = false
			res.Error = out.Error
		}
	case "stop":
		out := runSub("stop")
		res.Output = strings.TrimSpace(out.Stdout + "\n" + out.Stderr)
		if out.ExitCode != 0 {
			res.Success = false
			res.Error = out.Error
		}
	case "restart":
		stopOut := runSub("stop")
		startOut := runSub("start")
		res.Output = strings.TrimSpace(
			"stop: " + strings.TrimSpace(stopOut.Stdout+" "+stopOut.Stderr) + "\n" +
				"start: " + strings.TrimSpace(startOut.Stdout+" "+startOut.Stderr),
		)
		if startOut.ExitCode != 0 {
			res.Success = false
			res.Error = startOut.Error
		}
	}

	res.StatusAfter = m.CLIStatus(ctx)
	return res, nil
}

// UsageOutput captures parsed and raw `agy usage --json` output.
type UsageOutput struct {
	ExitCode   int    `json:"exit_code"`
	Data       any    `json:"data,omitempty"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// UpdateOutput captures `agy update` results.
type UpdateOutput struct {
	VersionBefore string `json:"version_before,omitempty"`
	VersionAfter  string `json:"version_after,omitempty"`
	ExitCode      int    `json:"exit_code"`
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	Error         string `json:"error,omitempty"`
}

// ConversationMaintainRequest configures `agy conversations clean|compact`.
type ConversationMaintainRequest struct {
	Action        string   `json:"action"`                    // clean | compact
	Workdir       string   `json:"workdir,omitempty"`
	IDs           []string `json:"ids,omitempty"`
	DryRun        bool     `json:"dry_run,omitempty"`
	OlderThan     string   `json:"older_than,omitempty"`      // clean: e.g. 30d, 2w, 24h
	MinSize       string   `json:"min_size,omitempty"`        // clean: e.g. 50MB, 1GB
	KeepRecent    int      `json:"keep_recent,omitempty"`     // clean
	Undo          bool     `json:"undo,omitempty"`            // compact
	DeleteBackups bool     `json:"delete_backups,omitempty"`  // compact
}

// MCPManageRequest configures `agy mcp list|add|remove|enable|disable`.
type MCPManageRequest struct {
	Action       string   `json:"action"`                  // list | add | remove | enable | disable
	Name         string   `json:"name,omitempty"`
	Type         string   `json:"type,omitempty"`          // stdio | http (for add)
	CommandOrURL string   `json:"command_or_url,omitempty"`
	Args         []string `json:"args,omitempty"`
	Env          []string `json:"env,omitempty"`           // KEY=VALUE
	Headers      []string `json:"headers,omitempty"`       // Key: Value
}

// PluginManageRequest configures `agy plugin list|install|uninstall|enable|disable`.
type PluginManageRequest struct {
	Action string `json:"action"`           // list | install | uninstall | enable | disable
	Target string `json:"target,omitempty"` // plugin name or plugin[@marketplace]
}

// ListConversations runs `agy conversations list` in the validated workdir (or default).
func (m *Manager) ListConversations(ctx context.Context, workdir string, limit int, sortBy string) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	dir, err := m.ValidateDir(workdir)
	if err != nil {
		return SimpleOutput{}, err
	}
	args := []string{"conversations", "list"}
	if limit > 0 {
		if limit > 500 {
			limit = 500
		}
		args = append(args, "--limit", strconv.Itoa(limit))
	}
	sortBy = strings.ToLower(strings.TrimSpace(sortBy))
	if sortBy != "" {
		if sortBy != "age" && sortBy != "size" {
			return SimpleOutput{}, fmt.Errorf("invalid sort %q: must be age or size", sortBy)
		}
		args = append(args, "--sort", sortBy)
	}
	return m.runSimple(ctx, bin, dir, 15*time.Second, args...), nil
}

// MaintainConversations runs `agy conversations clean` or `agy conversations compact`.
func (m *Manager) MaintainConversations(ctx context.Context, req ConversationMaintainRequest) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	dir, err := m.ValidateDir(req.Workdir)
	if err != nil {
		return SimpleOutput{}, err
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "clean" && action != "compact" {
		return SimpleOutput{}, fmt.Errorf("invalid action %q: must be clean or compact", req.Action)
	}

	args := []string{"conversations", action}
	if req.DryRun {
		args = append(args, "--dry-run")
	} else {
		args = append(args, "--yes")
	}

	if action == "clean" {
		if err := validateSafeArg("older_than", req.OlderThan); err != nil {
			return SimpleOutput{}, err
		}
		if err := validateSafeArg("min_size", req.MinSize); err != nil {
			return SimpleOutput{}, err
		}
		if strings.TrimSpace(req.OlderThan) != "" {
			args = append(args, "--older-than", strings.TrimSpace(req.OlderThan))
		}
		if strings.TrimSpace(req.MinSize) != "" {
			args = append(args, "--min-size", strings.TrimSpace(req.MinSize))
		}
		if req.KeepRecent > 0 {
			args = append(args, "--keep-recent", strconv.Itoa(req.KeepRecent))
		}
	} else {
		if req.Undo {
			args = append(args, "--undo")
		}
		if req.DeleteBackups {
			args = append(args, "--delete-backups")
		}
	}

	for _, id := range req.IDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if err := validateSafeArg("conversation_id", id); err != nil {
			return SimpleOutput{}, err
		}
		args = append(args, id)
	}

	return m.runSimple(ctx, bin, dir, 60*time.Second, args...), nil
}

// Usage runs `agy usage --json`.
func (m *Manager) Usage(ctx context.Context) (UsageOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return UsageOutput{}, err
	}
	res := m.runSimple(ctx, bin, "", 20*time.Second, "usage", "--json")
	out := UsageOutput{
		ExitCode:   res.ExitCode,
		Stdout:     res.Stdout,
		Stderr:     res.Stderr,
		DurationMs: res.DurationMs,
		Error:      res.Error,
	}
	if trimmed := strings.TrimSpace(res.Stdout); trimmed != "" {
		var parsed any
		if jsonErr := json.Unmarshal([]byte(trimmed), &parsed); jsonErr == nil {
			out.Data = parsed
		}
	}
	return out, nil
}

// UpdateCLI runs `agy update` and compares versions before and after.
func (m *Manager) UpdateCLI(ctx context.Context) (UpdateOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return UpdateOutput{}, err
	}
	before := strings.TrimSpace(m.runSimple(ctx, bin, "", 8*time.Second, "--version").Stdout)
	res := m.runSimple(ctx, bin, "", 180*time.Second, "update")
	after := strings.TrimSpace(m.runSimple(ctx, bin, "", 8*time.Second, "--version").Stdout)
	return UpdateOutput{
		VersionBefore: before,
		VersionAfter:  after,
		ExitCode:      res.ExitCode,
		Stdout:        res.Stdout,
		Stderr:        res.Stderr,
		DurationMs:    res.DurationMs,
		Error:         res.Error,
	}, nil
}

// Changelog runs `agy changelog` and returns up to maxLines lines (default 200).
func (m *Manager) Changelog(ctx context.Context, maxLines int) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	res := m.runSimple(ctx, bin, "", 15*time.Second, "changelog")
	if maxLines <= 0 {
		maxLines = 200
	}
	if res.Stdout != "" {
		lines := strings.Split(res.Stdout, "\n")
		if len(lines) > maxLines {
			res.Stdout = strings.Join(lines[:maxLines], "\n") + fmt.Sprintf("\n... (%d more lines truncated)", len(lines)-maxLines)
		}
	}
	return res, nil
}

// ManageMCP runs `agy mcp <list|add|remove|enable|disable>`.
func (m *Manager) ManageMCP(ctx context.Context, req MCPManageRequest) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "list":
		return m.runSimple(ctx, bin, "", 15*time.Second, "mcp", "list"), nil
	case "remove", "enable", "disable":
		if strings.TrimSpace(req.Name) == "" {
			return SimpleOutput{}, fmt.Errorf("name is required for action %q", action)
		}
		if err := validateSafeArg("name", req.Name); err != nil {
			return SimpleOutput{}, err
		}
		return m.runSimple(ctx, bin, "", 15*time.Second, "mcp", action, strings.TrimSpace(req.Name)), nil
	case "add":
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.CommandOrURL) == "" {
			return SimpleOutput{}, fmt.Errorf("name and command_or_url are required for mcp add")
		}
		if err := validateSafeArg("name", req.Name); err != nil {
			return SimpleOutput{}, err
		}
		if err := validateSafeArg("command_or_url", req.CommandOrURL); err != nil {
			return SimpleOutput{}, err
		}
		args := []string{"mcp", "add"}
		if t := strings.ToLower(strings.TrimSpace(req.Type)); t != "" {
			if t != "stdio" && t != "http" {
				return SimpleOutput{}, fmt.Errorf("invalid type %q: must be stdio or http", req.Type)
			}
			args = append(args, "--type", t)
		}
		for _, env := range req.Env {
			env = strings.TrimSpace(env)
			if env == "" {
				continue
			}
			if !strings.Contains(env, "=") || strings.ContainsAny(env, "\r\n") {
				return SimpleOutput{}, fmt.Errorf("invalid env entry %q: expected KEY=value", env)
			}
			args = append(args, "--env", env)
		}
		for _, h := range req.Headers {
			h = strings.TrimSpace(h)
			if h == "" {
				continue
			}
			if !strings.Contains(h, ":") || strings.ContainsAny(h, "\r\n") {
				return SimpleOutput{}, fmt.Errorf("invalid header entry %q: expected Key: Value", h)
			}
			args = append(args, "--header", h)
		}
		args = append(args, strings.TrimSpace(req.Name), strings.TrimSpace(req.CommandOrURL))
		if len(req.Args) > 0 {
			args = append(args, "--")
			args = append(args, req.Args...)
		}
		return m.runSimple(ctx, bin, "", 15*time.Second, args...), nil
	default:
		return SimpleOutput{}, fmt.Errorf("invalid action %q: must be list, add, remove, enable, or disable", req.Action)
	}
}

// ManagePlugin runs `agy plugin <list|install|uninstall|enable|disable>`.
func (m *Manager) ManagePlugin(ctx context.Context, req PluginManageRequest) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "list":
		return m.runSimple(ctx, bin, "", 15*time.Second, "plugin", "list", "--json"), nil
	case "install", "uninstall", "enable", "disable":
		if strings.TrimSpace(req.Target) == "" {
			return SimpleOutput{}, fmt.Errorf("target is required for plugin %s", action)
		}
		if err := validateSafeArg("target", req.Target); err != nil {
			return SimpleOutput{}, err
		}
		timeout := 20 * time.Second
		if action == "install" {
			timeout = 90 * time.Second
		}
		return m.runSimple(ctx, bin, "", timeout, "plugin", action, strings.TrimSpace(req.Target)), nil
	default:
		return SimpleOutput{}, fmt.Errorf("invalid action %q: must be list, install, uninstall, enable, or disable", req.Action)
	}
}

// ListModels runs `agy models`.
func (m *Manager) ListModels(ctx context.Context) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	return m.runSimple(ctx, bin, "", 15*time.Second, "models"), nil
}

// ListAgents runs `agy agents`.
func (m *Manager) ListAgents(ctx context.Context) (SimpleOutput, error) {
	bin, err := m.ResolveBin()
	if err != nil {
		return SimpleOutput{}, err
	}
	return m.runSimple(ctx, bin, "", 15*time.Second, "agents"), nil
}

func (m *Manager) runSimple(ctx context.Context, bin, dir string, timeout time.Duration, args ...string) SimpleOutput {
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := m.execCmd(runCtx, bin, args)
	if dir != "" {
		cmd.Dir = dir
	}
	hideWindow(cmd)
	m.applyProxyEnv(cmd)

	maxBytes := m.cfg.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = 131072
	}
	outBuf := &boundedBuffer{limit: maxBytes}
	errBuf := &boundedBuffer{limit: maxBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	err := cmd.Run()
	dur := time.Since(start).Milliseconds()

	res := SimpleOutput{
		Stdout:     outBuf.String(),
		Stderr:     errBuf.String(),
		DurationMs: dur,
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res.ExitCode = -1
		res.Error = fmt.Sprintf("command timed out after %s", timeout)
		return res
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		res.Error = err.Error()
	}
	return res
}

func listAgyProcesses(ctx context.Context) ([]ProcessInfo, error) {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if runtime.GOOS == "windows" {
		psCmd := `$ErrorActionPreference='SilentlyContinue'; $items = @(Get-CimInstance Win32_Process | Where-Object { $_.Name -match '^agy(\.exe)?$' } | Select-Object @{N='pid';E={[int]$_.ProcessId}}, @{N='name';E={$_.Name}}, @{N='command_line';E={$_.CommandLine}}); if ($items.Count -eq 0) { '[]' } else { $items | ConvertTo-Json -Compress }`
		cmd := exec.CommandContext(runCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", psCmd)
		hideWindow(cmd)
		out, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(string(out))
		if trimmed == "" || trimmed == "null" {
			return []ProcessInfo{}, nil
		}
		if strings.HasPrefix(trimmed, "{") {
			var one ProcessInfo
			if err := json.Unmarshal([]byte(trimmed), &one); err == nil && one.PID > 0 {
				return []ProcessInfo{one}, nil
			}
			return []ProcessInfo{}, nil
		}
		var list []ProcessInfo
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, err
		}
		return list, nil
	}

	out, err := exec.CommandContext(runCtx, "ps", "-eo", "pid=,comm=,args=").Output()
	if err != nil {
		return nil, err
	}
	var list []ProcessInfo
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		comm := filepath.Base(fields[1])
		if comm != "agy" {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			continue
		}
		cmdLine := ""
		if len(fields) >= 3 {
			cmdLine = strings.Join(fields[2:], " ")
		}
		list = append(list, ProcessInfo{PID: pid, Name: comm, CommandLine: cmdLine})
	}
	return list, nil
}

func killProcessTree(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	if runtime.GOOS == "windows" {
		cmd := exec.Command("taskkill.exe", "/PID", strconv.Itoa(pid), "/T", "/F")
		hideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("taskkill %d: %w (%s)", pid, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
