package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"strconv"
)

// Config holds runtime configuration loaded from env vars and an optional .env file.
type Config struct {
	ListenAddr               string
	TeamDomain               string
	PolicyAUD                string
	AccessLocalDev           bool
	AccessAllowServiceTokens bool
	MCPBearerToken           string

	AgyBin             string
	AgyConfigDir       string
	AgyDesktopDataDir  string
	AgyCLIDataDir      string
	AgyProxy           string
	AgyNoProxy         string
	DefaultWorkdir     string
	AllowedDirs        []string
	AllowTurbo         bool
	DefaultMode        string
	DefaultModel       string
	DefaultEffort      string
	DefaultTimeoutSec  int
	MaxTimeoutSec      int
	DefaultSyncWaitSec int
	MaxConcurrent      int
	MaxOutputBytes     int
	TaskRetention      int
	AuditLogFile       string
}

// Load parses configuration from an optional env file (without overwriting existing OS env vars)
// and environment variables.
func Load(envFile string) (Config, error) {
	if envFile == "" {
		envFile = strings.TrimSpace(os.Getenv("ENV_FILE"))
	}
	if envFile != "" {
		if err := loadEnvFile(envFile); err != nil {
			return Config{}, err
		}
	}

	maxTimeout := clampInt(envInt("AGY_MAX_TIMEOUT_SEC", 1800), 30, 7200)
	defTimeout := clampInt(envInt("AGY_DEFAULT_TIMEOUT_SEC", 300), 10, maxTimeout)

	cfg := Config{
		ListenAddr:               envOrDefault("LISTEN_ADDR", "127.0.0.1:8788"),
		TeamDomain:               strings.TrimRight(strings.TrimSpace(os.Getenv("TEAM_DOMAIN")), "/"),
		PolicyAUD:                strings.TrimSpace(os.Getenv("POLICY_AUD")),
		AccessLocalDev:           envBool("ACCESS_LOCAL_DEV", false),
		AccessAllowServiceTokens: envBool("ACCESS_ALLOW_SERVICE_TOKENS", true),
		MCPBearerToken:           strings.TrimSpace(os.Getenv("MCP_BEARER_TOKEN")),

		AgyBin:             envOrDefault("AGY_BIN", "agy"),
		AgyConfigDir:       strings.TrimSpace(os.Getenv("AGY_CONFIG_DIR")),
		AgyDesktopDataDir:  strings.TrimSpace(os.Getenv("AGY_DESKTOP_DATA_DIR")),
		AgyCLIDataDir:      strings.TrimSpace(os.Getenv("AGY_CLI_DATA_DIR")),
		AgyProxy:           strings.TrimSpace(os.Getenv("AGY_PROXY")),
		AgyNoProxy:         envOrDefault("AGY_NO_PROXY", "localhost,127.0.0.1,::1"),
		DefaultWorkdir:     strings.TrimSpace(os.Getenv("AGY_DEFAULT_WORKDIR")),
		AllowedDirs:        parseAllowedDirs(os.Getenv("AGY_ALLOWED_DIRS")),
		AllowTurbo:         envBool("AGY_ALLOW_TURBO", true),
		DefaultMode:        strings.TrimSpace(os.Getenv("AGY_DEFAULT_MODE")),
		DefaultModel:       strings.TrimSpace(os.Getenv("AGY_DEFAULT_MODEL")),
		DefaultEffort:      strings.TrimSpace(os.Getenv("AGY_DEFAULT_EFFORT")),
		DefaultTimeoutSec:  defTimeout,
		MaxTimeoutSec:      maxTimeout,
		DefaultSyncWaitSec: clampInt(envInt("AGY_DEFAULT_SYNC_WAIT_SEC", 45), 0, 90),
		MaxConcurrent:      clampInt(envInt("AGY_MAX_CONCURRENT", 3), 1, 16),
		MaxOutputBytes:     clampInt(envInt("AGY_MAX_OUTPUT_BYTES", 131072), 8192, 2097152),
		TaskRetention:      clampInt(envInt("AGY_TASK_RETENTION", 100), 10, 1000),
		AuditLogFile:       strings.TrimSpace(os.Getenv("AUDIT_LOG_FILE")),
	}

	if cfg.TeamDomain != "" && !strings.HasPrefix(cfg.TeamDomain, "https://") {
		return Config{}, fmt.Errorf("TEAM_DOMAIN must start with https://")
	}

	switch cfg.DefaultMode {
	case "", "plan", "accept-edits", "auto":
	default:
		return Config{}, fmt.Errorf("invalid AGY_DEFAULT_MODE %q: must be empty, plan, accept-edits, or auto", cfg.DefaultMode)
	}

	return cfg, nil
}

func parseAllowedDirs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var parts []string
	if strings.Contains(raw, ",") {
		parts = strings.Split(raw, ",")
	} else {
		parts = filepath.SplitList(raw)
	}
	var out []string
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		key := strings.ToLower(clean)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func loadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open env file %q: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan env file %q: %w", path, err)
	}
	return nil
}

func envOrDefault(key, def string) string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	return v
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return def
	}
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}
