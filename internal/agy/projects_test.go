package agy

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Scluzlep/agy-mcp/internal/config"
)

func TestProjectsCreateListAndWorkspaces(t *testing.T) {
	tmpRoot := t.TempDir()
	cfgDir := filepath.Join(tmpRoot, "cfg")
	wsRoot := filepath.Join(tmpRoot, "workspaces")
	projFolder := filepath.Join(wsRoot, "demo-app")
	otherFolder := filepath.Join(wsRoot, "git-app")
	outsideFolder := filepath.Join(tmpRoot, "outside")

	for _, d := range []string{cfgDir, projFolder, filepath.Join(otherFolder, ".git"), outsideFolder} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	mgr := NewManager(context.Background(), config.Config{
		AgyConfigDir:   cfgDir,
		DefaultWorkdir: wsRoot,
		AllowedDirs:    []string{wsRoot},
	})

	created, err := mgr.CreateProject(CreateProjectRequest{
		Name:    "demo-app",
		Folders: []string{projFolder},
	})
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	if created.ID == "" || len(created.Folders) != 1 || created.Folders[0] != projFolder {
		t.Fatalf("unexpected created project: %+v", created)
	}

	// Reject duplicate name unless AllowDuplicate=true.
	if _, err := mgr.CreateProject(CreateProjectRequest{Name: "Demo-App"}); err == nil {
		t.Fatalf("expected duplicate project name error")
	}

	// Reject folder outside AGY_ALLOWED_DIRS.
	if _, err := mgr.CreateProject(CreateProjectRequest{Name: "bad", Folders: []string{outsideFolder}}); err == nil {
		t.Fatalf("expected outside folder error")
	}

	// CreateDirs inside AGY_ALLOWED_DIRS works.
	newDir := filepath.Join(wsRoot, "created-sub")
	created2, err := mgr.CreateProject(CreateProjectRequest{
		Name:       "created-sub",
		Folders:    []string{newDir},
		CreateDirs: true,
	})
	if err != nil {
		t.Fatalf("CreateProject with CreateDirs failed: %v", err)
	}
	if _, err := os.Stat(newDir); err != nil {
		t.Fatalf("expected created-sub dir to exist: %v", err)
	}

	list, err := mgr.ListProjects("")
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 projects, got %d", len(list))
	}

	filtered, err := mgr.ListProjects("created")
	if err != nil || len(filtered) != 1 || filtered[0].ID != created2.ID {
		t.Fatalf("filtered ListProjects unexpected: %+v err=%v", filtered, err)
	}

	root, dirs, err := mgr.ListWorkspaces("")
	if err != nil {
		t.Fatalf("ListWorkspaces failed: %v", err)
	}
	if root != wsRoot || len(dirs) != 3 {
		t.Fatalf("unexpected workspaces: root=%q dirs=%+v", root, dirs)
	}
	foundGit := false
	for _, d := range dirs {
		if d.Name == "git-app" && d.IsGitRepo {
			foundGit = true
		}
	}
	if !foundGit {
		t.Fatalf("expected git-app to have IsGitRepo=true, got %+v", dirs)
	}
}

func TestEncodeDecodeFileURI(t *testing.T) {
	if runtime.GOOS == "windows" {
		got := decodeFileURI("file:///d%3A/example/repo")
		if got != `D:\example\repo` {
			t.Fatalf("expected D:\\example\\repo, got %q", got)
		}
		enc := encodeFileURI(`D:\example\repo`)
		if enc != "file:///d%3A/example/repo" {
			t.Fatalf("expected file:///d%%3A/example/repo, got %q", enc)
		}
	} else {
		got := decodeFileURI("file:///opt/example/repo")
		if got != "/opt/example/repo" {
			t.Fatalf("expected /opt/example/repo, got %q", got)
		}
	}
}
