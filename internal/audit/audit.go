package audit

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Entry represents a single audited MCP or Web UI invocation.
type Entry struct {
	Timestamp  string `json:"ts"`
	Actor      string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	Tool       string `json:"tool"`
	TaskID     string `json:"task_id,omitempty"`
	Workdir    string `json:"workdir,omitempty"`
	Project    string `json:"project,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Turbo      bool   `json:"turbo,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Summary    string `json:"summary,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Logger writes JSONL audit records to a file or structured slog.
type Logger struct {
	mu       sync.Mutex
	filePath string
}

// NewLogger creates a Logger. Parent directories for filePath are created automatically.
func NewLogger(filePath string) (*Logger, error) {
	if filePath != "" {
		dir := filepath.Dir(filePath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create audit log dir %q: %w", dir, err)
			}
		}
	}
	return &Logger{filePath: filePath}, nil
}

// Log writes an audit entry synchronously.
func (l *Logger) Log(entry Entry) {
	if l == nil {
		return
	}
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}

	if l.filePath == "" {
		slog.Info("audit",
			"actor", entry.Actor,
			"actor_kind", entry.ActorKind,
			"tool", entry.Tool,
			"task_id", entry.TaskID,
			"workdir", entry.Workdir,
			"project", entry.Project,
			"mode", entry.Mode,
			"turbo", entry.Turbo,
			"exit_code", entry.ExitCode,
			"duration_ms", entry.DurationMs,
			"summary", entry.Summary,
			"error", entry.Error,
		)
		return
	}

	line, err := json.Marshal(entry)
	if err != nil {
		slog.Error("marshal audit entry", "err", err)
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	f, err := os.OpenFile(l.filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		slog.Error("open audit log", "path", l.filePath, "err", err)
		return
	}
	defer f.Close()

	_, _ = f.Write(append(line, '\n'))
}
