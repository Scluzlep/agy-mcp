package agy

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Scluzlep/agy-mcp/internal/config"
)

func TestListAndImportDesktopConversation(t *testing.T) {
	tmp := t.TempDir()
	desktopDir := filepath.Join(tmp, "desktop")
	cliDir := filepath.Join(tmp, "cli")
	if err := os.MkdirAll(filepath.Join(desktopDir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(desktopDir, "brain", "conv-abc-123", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create synthetic desktop conversation db
	cid := "conv-abc-123"
	convDBPath := filepath.Join(desktopDir, "conversations", cid+".db")
	convDB, err := sql.Open("sqlite", sqliteReadWriteDSN(convDBPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := convDB.Exec(`CREATE TABLE steps (idx integer PRIMARY KEY, note text); INSERT INTO steps (idx, note) VALUES (1, 'hello desktop');`); err != nil {
		t.Fatal(err)
	}
	_ = convDB.Close()

	// Create synthetic brain artifact
	if err := os.WriteFile(filepath.Join(desktopDir, "brain", cid, "notes", "plan.md"), []byte("# Plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create synthetic desktop conversation_summaries.db
	sumPath := filepath.Join(desktopDir, "conversation_summaries.db")
	sumDB, err := sql.Open("sqlite", sqliteReadWriteDSN(sumPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sumDB.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id text PRIMARY KEY,
			title text NOT NULL DEFAULT '',
			preview text NOT NULL DEFAULT '',
			step_count integer NOT NULL DEFAULT 0,
			last_modified_time datetime NOT NULL,
			workspace_uris text NOT NULL,
			project_id text NOT NULL DEFAULT '',
			app_data_dir text NOT NULL DEFAULT ''
		);
		INSERT INTO conversation_summaries (conversation_id, title, preview, step_count, last_modified_time, workspace_uris, project_id, app_data_dir)
		VALUES ('conv-abc-123', 'Sample Desktop Thread', 'Testing clone flow', 12, '2026-12-13 10:00:00', '["file:///opt/example/app"]', 'proj-1', '/tmp/desktop');
	`); err != nil {
		t.Fatal(err)
	}
	_ = sumDB.Close()

	mgr := NewManager(context.Background(), config.Config{
		AgyDesktopDataDir: desktopDir,
		AgyCLIDataDir:     cliDir,
	})

	list, err := mgr.ListDesktopConversations(context.Background(), "Desktop", "proj-1", 10)
	if err != nil {
		t.Fatalf("ListDesktopConversations failed: %v", err)
	}
	if len(list) != 1 || list[0].ConversationID != cid || list[0].AlreadyInCLI {
		t.Fatalf("unexpected list result: %+v", list)
	}

	res, err := mgr.ImportDesktopConversation(context.Background(), cid, false)
	if err != nil {
		t.Fatalf("ImportDesktopConversation failed: %v", err)
	}
	if res.BrainFilesCopied != 1 || res.Overwritten || res.Title != "Sample Desktop Thread" {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// Overwrite protection check
	if _, err := mgr.ImportDesktopConversation(context.Background(), cid, false); err == nil {
		t.Fatalf("expected overwrite protection error")
	}

	// Verify cloned DB contains steps and CLI summary row exists
	clonedDB, err := sql.Open("sqlite", sqliteReadOnlyDSN(res.TargetDBPath))
	if err != nil {
		t.Fatal(err)
	}
	defer clonedDB.Close()
	var note string
	if err := clonedDB.QueryRow(`SELECT note FROM steps WHERE idx = 1`).Scan(&note); err != nil || note != "hello desktop" {
		t.Fatalf("unexpected cloned step note=%q err=%v", note, err)
	}

	listAfter, err := mgr.ListDesktopConversations(context.Background(), "", "", 10)
	if err != nil || len(listAfter) != 1 || !listAfter[0].AlreadyInCLI {
		t.Fatalf("expected AlreadyInCLI=true after import, got %+v err=%v", listAfter, err)
	}
}
