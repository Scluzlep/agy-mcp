//go:build !windows

package winservice

import (
	"context"
	"fmt"
)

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

var errWindowsOnly = fmt.Errorf("Windows service/task management is only supported on Windows; use systemd or launchd on this OS")

// HideConsole is a no-op on non-Windows platforms.
func HideConsole() {}

// IsWindowsService reports false on non-Windows platforms.
func IsWindowsService() (bool, error) {
	return false, nil
}

// Run is unsupported on non-Windows platforms.
func Run(_ string, _ func(ctx context.Context) error) error {
	return errWindowsOnly
}

// Install is unsupported on non-Windows platforms.
func Install(_ InstallOptions) error {
	return errWindowsOnly
}

// Uninstall is unsupported on non-Windows platforms.
func Uninstall(_ string) error {
	return errWindowsOnly
}

// Start is unsupported on non-Windows platforms.
func Start(_ string) error {
	return errWindowsOnly
}

// Stop is unsupported on non-Windows platforms.
func Stop(_ string) error {
	return errWindowsOnly
}

// Restart is unsupported on non-Windows platforms.
func Restart(_ string) error {
	return errWindowsOnly
}

// Status is unsupported on non-Windows platforms.
func Status(_ string) (ServiceStatus, error) {
	return ServiceStatus{}, errWindowsOnly
}

// InstallScheduledTask is unsupported on non-Windows platforms.
func InstallScheduledTask(_ InstallOptions) (string, error) {
	return "", errWindowsOnly
}

// ManageScheduledTask is unsupported on non-Windows platforms.
func ManageScheduledTask(_, _ string) (string, error) {
	return "", errWindowsOnly
}
