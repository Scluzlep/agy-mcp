//go:build windows

package winservice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

var (
	kernel32DLL   = windows.NewLazySystemDLL("kernel32.dll")
	procFreeCon   = kernel32DLL.NewProc("FreeConsole")
)

// HideConsole detaches the process from any allocated Windows console window.
func HideConsole() {
	_, _, _ = procFreeCon.Call()
}

// InstallOptions configures Windows Service or Task Scheduler registration.
type InstallOptions struct {
	Name        string
	DisplayName string
	Description string
	EnvFile     string
	User        string
	Password    string
	Highest     bool
}

// ServiceStatus describes the current Windows Service state.
type ServiceStatus struct {
	Name      string
	Installed bool
	State     string
	PID       uint32
	StartType string
	Account   string
}

// IsWindowsService reports whether the current process is running under Windows SCM.
func IsWindowsService() (bool, error) {
	return svc.IsWindowsService()
}

// Run executes runFn inside the Windows Service Control Manager lifecycle.
func Run(serviceName string, runFn func(ctx context.Context) error) error {
	return svc.Run(serviceName, &scmHandler{runFn: runFn})
}

type scmHandler struct {
	runFn func(ctx context.Context) error
}

func (h *scmHandler) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const cmdsAccepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- h.runFn(ctx)
	}()

	changes <- svc.Status{State: svc.Running, Accepts: cmdsAccepted}

	for {
		select {
		case err := <-errCh:
			changes <- svc.Status{State: svc.StopPending}
			if err != nil {
				return false, 1
			}
			return false, 0
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-errCh:
				case <-time.After(15 * time.Second):
				}
				return false, 0
			}
		}
	}
}

// Install registers agy-mcp as a Windows Service (requires Administrator privileges).
func Install(opts InstallOptions) error {
	if opts.Name == "" {
		opts.Name = "AgyMCP"
	}
	if opts.DisplayName == "" {
		opts.DisplayName = "Antigravity CLI MCP Server (agy-mcp)"
	}
	if opts.Description == "" {
		opts.Description = "Exposes local Antigravity CLI over Streamable HTTP MCP with Cloudflare Access authentication."
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return fmt.Errorf("abs executable path: %w", err)
	}

	var args []string
	if opts.EnvFile != "" {
		absEnv, err := filepath.Abs(opts.EnvFile)
		if err != nil {
			return fmt.Errorf("abs env-file: %w", err)
		}
		args = append(args, "--env-file", absEnv)
	}
	args = append(args, "--service-name", opts.Name)

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect service manager (run PowerShell as Administrator): %w", err)
	}
	defer m.Disconnect()

	if existing, err := m.OpenService(opts.Name); err == nil {
		existing.Close()
		return fmt.Errorf("service %q already exists; uninstall it first or use start/restart", opts.Name)
	}

	cfg := mgr.Config{
		StartType:        mgr.StartAutomatic,
		DisplayName:      opts.DisplayName,
		Description:      opts.Description,
		ServiceStartName: opts.User,
		Password:         opts.Password,
	}

	s, err := m.CreateService(opts.Name, exePath, cfg, args...)
	if err != nil {
		return fmt.Errorf("create service %q: %w", opts.Name, err)
	}
	defer s.Close()

	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}, 86400)

	return nil
}

// Uninstall stops (if running) and removes the Windows Service.
func Uninstall(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect service manager (run as Administrator): %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("open service %q: %w", name, err)
	}
	defer s.Close()

	if st, err := s.Query(); err == nil && st.State != svc.Stopped {
		_, _ = s.Control(svc.Stop)
		waitForState(s, svc.Stopped, 15*time.Second)
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("delete service %q: %w", name, err)
	}
	return nil
}

// Start starts an installed Windows Service.
func Start(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect service manager (run as Administrator): %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("open service %q: %w", name, err)
	}
	defer s.Close()

	if err := s.Start(); err != nil {
		return fmt.Errorf("start service %q: %w", name, err)
	}
	if !waitForState(s, svc.Running, 15*time.Second) {
		return fmt.Errorf("service %q did not reach Running state within 15s", name)
	}
	return nil
}

// Stop stops a running Windows Service.
func Stop(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect service manager (run as Administrator): %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("open service %q: %w", name, err)
	}
	defer s.Close()

	st, err := s.Query()
	if err == nil && st.State == svc.Stopped {
		return nil
	}
	if _, err := s.Control(svc.Stop); err != nil {
		return fmt.Errorf("stop service %q: %w", name, err)
	}
	if !waitForState(s, svc.Stopped, 15*time.Second) {
		return fmt.Errorf("service %q did not reach Stopped state within 15s", name)
	}
	return nil
}

// Restart stops and starts an installed Windows Service.
func Restart(name string) error {
	if err := Stop(name); err != nil {
		return err
	}
	return Start(name)
}

// Status queries the status of a Windows Service.
func Status(name string) (ServiceStatus, error) {
	out := ServiceStatus{Name: name}
	m, err := mgr.Connect()
	if err != nil {
		// mgr.Connect requests SC_MANAGER_ALL_ACCESS, which requires elevation.
		// Fall back to read-only sc.exe query so status works in non-admin shells too.
		return queryServiceReadOnly(name)
	}
	defer m.Disconnect()

	s, err := m.OpenService(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(strings.ToLower(err.Error()), "does not exist") {
			out.Installed = false
			out.State = "not_installed"
			return out, nil
		}
		return out, fmt.Errorf("open service %q: %w", name, err)
	}
	defer s.Close()

	out.Installed = true
	st, err := s.Query()
	if err == nil {
		out.PID = st.ProcessId
		out.State = stateString(st.State)
	}
	cfg, err := s.Config()
	if err == nil {
		out.Account = cfg.ServiceStartName
		out.StartType = startTypeString(cfg.StartType)
	}
	return out, nil
}

func queryServiceReadOnly(name string) (ServiceStatus, error) {
	out := ServiceStatus{Name: name}
	raw, err := exec.Command("sc.exe", "queryex", name).CombinedOutput()
	text := string(raw)
	if err != nil {
		lower := strings.ToLower(text)
		if strings.Contains(lower, "1060") || strings.Contains(lower, "does not exist") {
			out.Installed = false
			out.State = "not_installed"
			return out, nil
		}
		return out, fmt.Errorf("sc queryex %q: %w (%s)", name, err, strings.TrimSpace(text))
	}
	out.Installed = true
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		upper := strings.ToUpper(line)
		switch {
		case strings.Contains(upper, "STATE") && strings.Contains(upper, ":"):
			_, val, _ := strings.Cut(line, ":")
			fields := strings.Fields(val)
			if len(fields) >= 2 {
				out.State = strings.ToLower(fields[len(fields)-1])
			}
		case strings.Contains(upper, "PID") && strings.Contains(upper, ":"):
			_, val, _ := strings.Cut(line, ":")
			var pid uint32
			if _, scanErr := fmt.Sscanf(strings.TrimSpace(val), "%d", &pid); scanErr == nil {
				out.PID = pid
			}
		}
	}
	return out, nil
}

func waitForState(s *mgr.Service, want svc.State, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := s.Query()
		if err == nil && st.State == want {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

func stateString(s svc.State) string {
	switch s {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start_pending"
	case svc.StopPending:
		return "stop_pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue_pending"
	case svc.PausePending:
		return "pause_pending"
	case svc.Paused:
		return "paused"
	default:
		return fmt.Sprintf("unknown(%d)", s)
	}
}

func startTypeString(t uint32) string {
	switch t {
	case mgr.StartAutomatic:
		return "automatic"
	case mgr.StartManual:
		return "manual"
	case mgr.StartDisabled:
		return "disabled"
	default:
		return fmt.Sprintf("unknown(%d)", t)
	}
}

// InstallScheduledTask registers agy-mcp in Windows Task Scheduler (runs at user logon,
// optionally with Highest privileges = Administrator when Highest is true).
func InstallScheduledTask(opts InstallOptions) (string, error) {
	if opts.Name == "" {
		opts.Name = "AgyMCP"
	}
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return "", fmt.Errorf("abs executable path: %w", err)
	}

	taskCmd := fmt.Sprintf(`conhost.exe --headless "%s" --hide-console`, exePath)
	if opts.EnvFile != "" {
		absEnv, err := filepath.Abs(opts.EnvFile)
		if err != nil {
			return "", fmt.Errorf("abs env-file: %w", err)
		}
		taskCmd += fmt.Sprintf(` --env-file "%s"`, absEnv)
	}

	args := []string{"/Create", "/F", "/TN", opts.Name, "/TR", taskCmd, "/SC", "ONLOGON"}
	if opts.Highest {
		args = append(args, "/RL", "HIGHEST")
	} else {
		args = append(args, "/RL", "LIMITED")
	}

	out, err := exec.Command("schtasks.exe", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("schtasks /Create failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// Remove default 72h execution limit, allow running on battery, and enable restart on failure.
	psCmd := fmt.Sprintf(
		`$s = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1); Set-ScheduledTask -TaskName '%s' -Settings $s`,
		strings.ReplaceAll(opts.Name, "'", "''"),
	)
	if psOut, psErr := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", psCmd).CombinedOutput(); psErr != nil {
		return fmt.Sprintf("%s (warning: failed to update task settings: %v %s)", strings.TrimSpace(string(out)), psErr, strings.TrimSpace(string(psOut))), nil
	}
	return strings.TrimSpace(string(out)), nil
}

// ManageScheduledTask runs /Delete, /Run, /End, or /Query on a scheduled task.
func ManageScheduledTask(name, action string) (string, error) {
	if name == "" {
		name = "AgyMCP"
	}
	var args []string
	switch action {
	case "uninstall":
		args = []string{"/Delete", "/F", "/TN", name}
	case "start":
		args = []string{"/Run", "/TN", name}
	case "stop":
		args = []string{"/End", "/TN", name}
	case "status":
		args = []string{"/Query", "/TN", name, "/V", "/FO", "LIST"}
	default:
		return "", fmt.Errorf("unsupported task action %q", action)
	}
	out, err := exec.Command("schtasks.exe", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("schtasks %s failed: %w (%s)", action, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
