package agy

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// ProjectInfo represents a saved Antigravity Project under ~/.gemini/config/projects/*.json.
type ProjectInfo struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Folders         []string `json:"folders,omitempty"`
	IsWorkspaceOnly bool     `json:"is_workspace_only"`
	FilePath        string   `json:"file_path,omitempty"`
}

// CreateProjectRequest defines parameters for registering a new Antigravity Project.
type CreateProjectRequest struct {
	Name           string   `json:"name"`
	Folders        []string `json:"folders,omitempty"`
	CreateDirs     bool     `json:"create_dirs,omitempty"`
	AllowDuplicate bool     `json:"allow_duplicate,omitempty"`
}

// WorkspaceEntry describes a directory inside a browsed workspace root.
type WorkspaceEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"is_git_repo"`
}

type rawProjectFile struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	ProjectResources struct {
		Resources []struct {
			FolderURI string `json:"folderUri,omitempty"`
		} `json:"resources"`
	} `json:"projectResources"`
	PermissionGrants map[string]any `json:"permissionGrants,omitempty"`
	Settings         map[string]any `json:"settings,omitempty"`
	IsWorkspaceOnly  bool           `json:"isWorkspaceOnly"`
}

// ResolveConfigDir returns the Antigravity config directory (~/.gemini/config unless AGY_CONFIG_DIR is set).
func (m *Manager) ResolveConfigDir() (string, error) {
	if d := strings.TrimSpace(m.cfg.AgyConfigDir); d != "" {
		return filepath.Abs(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "config"), nil
}

// ListProjects reads saved Antigravity projects from <AgyConfigDir>/projects/*.json.
func (m *Manager) ListProjects(query string) ([]ProjectInfo, error) {
	cfgDir, err := m.ResolveConfigDir()
	if err != nil {
		return nil, err
	}
	projDir := filepath.Join(cfgDir, "projects")
	entries, err := os.ReadDir(projDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []ProjectInfo{}, nil
		}
		return nil, fmt.Errorf("read projects dir %q: %w", projDir, err)
	}

	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]ProjectInfo, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
			continue
		}
		fullPath := filepath.Join(projDir, ent.Name())
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var raw rawProjectFile
		if err := json.Unmarshal(data, &raw); err != nil || strings.TrimSpace(raw.ID) == "" {
			continue
		}
		folders := make([]string, 0, len(raw.ProjectResources.Resources))
		for _, r := range raw.ProjectResources.Resources {
			if r.FolderURI != "" {
				folders = append(folders, decodeFileURI(r.FolderURI))
			}
		}
		info := ProjectInfo{
			ID:              raw.ID,
			Name:            raw.Name,
			Folders:         folders,
			IsWorkspaceOnly: raw.IsWorkspaceOnly,
			FilePath:        fullPath,
		}
		if q != "" && !projectMatches(info, q) {
			continue
		}
		out = append(out, info)
	}

	sort.Slice(out, func(i, j int) bool {
		ni := strings.ToLower(out[i].Name)
		nj := strings.ToLower(out[j].Name)
		if ni != nj {
			return ni < nj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// CreateProject writes a new Antigravity Project JSON under <AgyConfigDir>/projects/<uuid>.json.
func (m *Manager) CreateProject(req CreateProjectRequest) (ProjectInfo, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return ProjectInfo{}, fmt.Errorf("project name must not be empty")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return ProjectInfo{}, fmt.Errorf("project name contains invalid control characters")
		}
	}

	if !req.AllowDuplicate {
		existing, err := m.ListProjects("")
		if err != nil {
			return ProjectInfo{}, err
		}
		for _, p := range existing {
			if strings.EqualFold(p.Name, name) {
				return ProjectInfo{}, fmt.Errorf("project %q already exists (id=%s); set allow_duplicate=true to create anyway", name, p.ID)
			}
		}
	}

	resolvedFolders := make([]string, 0, len(req.Folders))
	for _, f := range req.Folders {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if req.CreateDirs {
			if err := m.ensureAllowedAndCreateDir(f); err != nil {
				return ProjectInfo{}, err
			}
		}
		abs, err := m.ValidateDir(f)
		if err != nil {
			return ProjectInfo{}, fmt.Errorf("folder %q: %w", f, err)
		}
		resolvedFolders = append(resolvedFolders, abs)
	}

	cfgDir, err := m.ResolveConfigDir()
	if err != nil {
		return ProjectInfo{}, err
	}
	projDir := filepath.Join(cfgDir, "projects")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		return ProjectInfo{}, fmt.Errorf("create projects dir: %w", err)
	}

	id := newUUIDv4()
	var raw rawProjectFile
	raw.ID = id
	raw.Name = name
	raw.PermissionGrants = map[string]any{"v2Migrated": true}
	raw.Settings = map[string]any{}
	raw.IsWorkspaceOnly = false
	for _, folder := range resolvedFolders {
		raw.ProjectResources.Resources = append(raw.ProjectResources.Resources, struct {
			FolderURI string `json:"folderUri,omitempty"`
		}{
			FolderURI: encodeFileURI(folder),
		})
	}

	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return ProjectInfo{}, fmt.Errorf("marshal project: %w", err)
	}
	data = append(data, '\n')

	targetPath := filepath.Join(projDir, id+".json")
	tmp, err := os.CreateTemp(projDir, ".project-*.tmp")
	if err != nil {
		return ProjectInfo{}, fmt.Errorf("create temp project file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return ProjectInfo{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return ProjectInfo{}, err
	}
	if err := tmp.Close(); err != nil {
		return ProjectInfo{}, err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return ProjectInfo{}, err
	}
	cleanup = false

	return ProjectInfo{
		ID:              id,
		Name:            name,
		Folders:         resolvedFolders,
		IsWorkspaceOnly: false,
		FilePath:        targetPath,
	}, nil
}

// ListWorkspaces enumerates direct subdirectories inside dir (or DefaultWorkdir / first AllowedDirs / cwd).
func (m *Manager) ListWorkspaces(dir string) (string, []WorkspaceEntry, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = strings.TrimSpace(m.cfg.DefaultWorkdir)
	}
	if dir == "" && len(m.cfg.AllowedDirs) > 0 {
		dir = m.cfg.AllowedDirs[0]
	}
	root, err := m.ValidateDir(dir)
	if err != nil {
		return "", nil, err
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, fmt.Errorf("read directory %q: %w", root, err)
	}

	out := make([]WorkspaceEntry, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		subPath := filepath.Join(root, ent.Name())
		_, gitErr := os.Stat(filepath.Join(subPath, ".git"))
		out = append(out, WorkspaceEntry{
			Name:      ent.Name(),
			Path:      subPath,
			IsGitRepo: gitErr == nil,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return root, out, nil
}

func (m *Manager) ensureAllowedAndCreateDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolve folder %q: %w", dir, err)
	}
	abs = filepath.Clean(abs)
	if len(m.cfg.AllowedDirs) > 0 {
		allowed := false
		for _, root := range m.cfg.AllowedDirs {
			if isPathWithin(abs, root) {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("folder %q is outside AGY_ALLOWED_DIRS", abs)
		}
	}
	return os.MkdirAll(abs, 0o755)
}

func projectMatches(p ProjectInfo, q string) bool {
	if strings.Contains(strings.ToLower(p.ID), q) || strings.Contains(strings.ToLower(p.Name), q) {
		return true
	}
	for _, f := range p.Folders {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func decodeFileURI(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return raw
	}
	decoded, err := url.PathUnescape(u.Path)
	if err != nil {
		decoded = u.Path
	}
	if runtime.GOOS == "windows" && len(decoded) >= 3 && decoded[0] == '/' && decoded[2] == ':' {
		decoded = strings.ToUpper(decoded[1:2]) + decoded[2:]
		decoded = filepath.FromSlash(decoded)
	}
	return decoded
}

func encodeFileURI(absPath string) string {
	slash := filepath.ToSlash(filepath.Clean(absPath))
	if runtime.GOOS == "windows" && len(slash) >= 2 && slash[1] == ':' {
		drive := strings.ToLower(slash[:1])
		rest := slash[2:]
		escapedRest := (&url.URL{Path: rest}).EscapedPath()
		return "file:///" + drive + "%3A" + escapedRest
	}
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return "file://" + (&url.URL{Path: slash}).EscapedPath()
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
