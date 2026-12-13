package agy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	convIDRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{4,127}$`)
	sqlColRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// DesktopConversationInfo summarizes a conversation stored by Antigravity Desktop App.
type DesktopConversationInfo struct {
	ConversationID   string   `json:"conversation_id"`
	Title            string   `json:"title"`
	Preview          string   `json:"preview,omitempty"`
	LastModifiedTime string   `json:"last_modified_time"`
	ProjectID        string   `json:"project_id,omitempty"`
	Workspaces       []string `json:"workspaces,omitempty"`
	StepCount        int      `json:"step_count"`
	AlreadyInCLI     bool     `json:"already_in_cli"`
}

// ImportResult summarizes cloning a Desktop conversation into the CLI store.
type ImportResult struct {
	ConversationID   string   `json:"conversation_id"`
	Title            string   `json:"title,omitempty"`
	ProjectID        string   `json:"project_id,omitempty"`
	Workspaces       []string `json:"workspaces,omitempty"`
	Overwritten      bool     `json:"overwritten"`
	BrainFilesCopied int      `json:"brain_files_copied"`
	TargetDBPath     string   `json:"target_db_path"`
	Note             string   `json:"note,omitempty"`
}

// ResolveDesktopDataDir returns ~/.gemini/antigravity unless AGY_DESKTOP_DATA_DIR is set.
func (m *Manager) ResolveDesktopDataDir() (string, error) {
	if d := strings.TrimSpace(m.cfg.AgyDesktopDataDir); d != "" {
		return filepath.Abs(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "antigravity"), nil
}

// ResolveCLIDataDir returns ~/.gemini/antigravity-cli unless AGY_CLI_DATA_DIR is set.
func (m *Manager) ResolveCLIDataDir() (string, error) {
	if d := strings.TrimSpace(m.cfg.AgyCLIDataDir); d != "" {
		return filepath.Abs(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "antigravity-cli"), nil
}

// ListDesktopConversations queries the Desktop App's conversation_summaries.db strictly read-only.
func (m *Manager) ListDesktopConversations(ctx context.Context, query, projectID string, limit int) ([]DesktopConversationInfo, error) {
	desktopDir, err := m.ResolveDesktopDataDir()
	if err != nil {
		return nil, err
	}
	cliDir, err := m.ResolveCLIDataDir()
	if err != nil {
		return nil, err
	}

	sumDB := filepath.Join(desktopDir, "conversation_summaries.db")
	if _, err := os.Stat(sumDB); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []DesktopConversationInfo{}, nil
		}
		return nil, fmt.Errorf("stat desktop summaries db: %w", err)
	}

	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(sumDB))
	if err != nil {
		return nil, fmt.Errorf("open desktop summaries db: %w", err)
	}
	defer db.Close()

	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}

	// Fetch a generous window and apply case-insensitive Go filtering cleanly.
	fetchLimit := limit
	q := strings.ToLower(strings.TrimSpace(query))
	pFilter := strings.TrimSpace(projectID)
	if q != "" || pFilter != "" {
		fetchLimit = 1000
	}

	rows, err := db.QueryContext(ctx, `
		SELECT conversation_id, title, preview, last_modified_time, project_id, workspace_uris, step_count
		FROM conversation_summaries
		ORDER BY last_modified_time DESC
		LIMIT ?
	`, fetchLimit)
	if err != nil {
		return nil, fmt.Errorf("query desktop conversation_summaries: %w", err)
	}
	defer rows.Close()

	out := make([]DesktopConversationInfo, 0, limit)
	for rows.Next() {
		var cid, title, preview, lastMod, projID, wsRaw string
		var steps int
		if err := rows.Scan(&cid, &title, &preview, &lastMod, &projID, &wsRaw, &steps); err != nil {
			return nil, fmt.Errorf("scan conversation summary: %w", err)
		}

		if pFilter != "" && !strings.EqualFold(projID, pFilter) {
			continue
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(cid), q) &&
				!strings.Contains(strings.ToLower(title), q) &&
				!strings.Contains(strings.ToLower(preview), q) &&
				!strings.Contains(strings.ToLower(wsRaw), q) {
				continue
			}
		}

		workspaces := decodeWorkspaceURIs(wsRaw)
		_, cliExistsErr := os.Stat(filepath.Join(cliDir, "conversations", cid+".db"))

		out = append(out, DesktopConversationInfo{
			ConversationID:   cid,
			Title:            title,
			Preview:          truncateText(preview, 240),
			LastModifiedTime: lastMod,
			ProjectID:        projID,
			Workspaces:       workspaces,
			StepCount:        steps,
			AlreadyInCLI:     cliExistsErr == nil,
		})
		if len(out) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ImportDesktopConversation safely clones a Desktop conversation (.db + brain/<id> + summary row)
// into the CLI data directory without writing to the Desktop directory.
func (m *Manager) ImportDesktopConversation(ctx context.Context, conversationID string, overwrite bool) (ImportResult, error) {
	cid := strings.TrimSpace(conversationID)
	if !convIDRegex.MatchString(cid) {
		return ImportResult{}, fmt.Errorf("invalid conversation_id %q", conversationID)
	}

	desktopDir, err := m.ResolveDesktopDataDir()
	if err != nil {
		return ImportResult{}, err
	}
	cliDir, err := m.ResolveCLIDataDir()
	if err != nil {
		return ImportResult{}, err
	}

	srcDB := filepath.Join(desktopDir, "conversations", cid+".db")
	if info, err := os.Stat(srcDB); err != nil || info.IsDir() {
		return ImportResult{}, fmt.Errorf("desktop conversation db not found for %q", cid)
	}

	cliConvsDir := filepath.Join(cliDir, "conversations")
	if err := os.MkdirAll(cliConvsDir, 0o755); err != nil {
		return ImportResult{}, fmt.Errorf("create cli conversations dir: %w", err)
	}

	dstDB := filepath.Join(cliConvsDir, cid+".db")
	_, dstExistsErr := os.Stat(dstDB)
	existed := dstExistsErr == nil
	if existed && !overwrite {
		return ImportResult{}, fmt.Errorf("conversation %q already exists in CLI (%s); pass overwrite=true to replace", cid, dstDB)
	}

	if err := cloneSQLiteReadOnly(ctx, srcDB, dstDB); err != nil {
		return ImportResult{}, fmt.Errorf("clone conversation db: %w", err)
	}

	// Copy brain/<id> artifacts if present.
	srcBrain := filepath.Join(desktopDir, "brain", cid)
	dstBrain := filepath.Join(cliDir, "brain", cid)
	brainCount := 0
	if info, err := os.Stat(srcBrain); err == nil && info.IsDir() {
		n, copyErr := copyDirClean(srcBrain, dstBrain)
		if copyErr != nil {
			return ImportResult{}, fmt.Errorf("copy brain artifacts: %w", copyErr)
		}
		brainCount = n
	}

	// Copy summary metadata row into CLI conversation_summaries.db if available.
	title, projID, workspaces, sumNote, sumErr := syncSummaryRow(ctx, desktopDir, cliDir, cid)
	if sumErr != nil {
		sumNote = "warning: summary row sync skipped (" + sumErr.Error() + "); conversation DB was still cloned"
	}

	return ImportResult{
		ConversationID:   cid,
		Title:            title,
		ProjectID:        projID,
		Workspaces:       workspaces,
		Overwritten:      existed,
		BrainFilesCopied: brainCount,
		TargetDBPath:     dstDB,
		Note:             sumNote,
	}, nil
}

func cloneSQLiteReadOnly(ctx context.Context, srcDB, dstDB string) error {
	dir := filepath.Dir(dstDB)
	tmpFile, err := os.CreateTemp(dir, ".import-*.db")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	_ = os.Remove(tmpPath) // VACUUM INTO requires target not to exist.

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
			_ = os.Remove(tmpPath + "-wal")
			_ = os.Remove(tmpPath + "-shm")
		}
	}()

	// Primary strategy: VACUUM INTO from read-only source connection.
	srcConn, err := sql.Open("sqlite", sqliteReadOnlyDSN(srcDB))
	if err == nil {
		_, vacErr := srcConn.ExecContext(ctx, "VACUUM INTO ?", tmpPath)
		_ = srcConn.Close()
		if vacErr == nil {
			if err := replaceFileClean(tmpPath, dstDB); err != nil {
				return err
			}
			cleanup = false
			return nil
		}
	}

	// Fallback: copy main DB + optional WAL/SHM to temp in CLI dir, checkpoint destination copy.
	if err := copyFile(srcDB, tmpPath); err != nil {
		return err
	}
	if _, err := os.Stat(srcDB + "-wal"); err == nil {
		_ = copyFile(srcDB+"-wal", tmpPath+"-wal")
	}
	if _, err := os.Stat(srcDB + "-shm"); err == nil {
		_ = copyFile(srcDB+"-shm", tmpPath+"-shm")
	}
	dstConn, err := sql.Open("sqlite", sqliteReadWriteDSN(tmpPath))
	if err != nil {
		return err
	}
	_, _ = dstConn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	_ = dstConn.Close()
	_ = os.Remove(tmpPath + "-wal")
	_ = os.Remove(tmpPath + "-shm")

	if err := replaceFileClean(tmpPath, dstDB); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func replaceFileClean(srcTmp, dst string) error {
	_ = os.Remove(dst + "-wal")
	_ = os.Remove(dst + "-shm")
	return os.Rename(srcTmp, dst)
}

func syncSummaryRow(ctx context.Context, desktopDir, cliDir, cid string) (title, projID string, workspaces []string, note string, err error) {
	srcSum := filepath.Join(desktopDir, "conversation_summaries.db")
	dstSum := filepath.Join(cliDir, "conversation_summaries.db")

	sConn, err := sql.Open("sqlite", sqliteReadOnlyDSN(srcSum))
	if err != nil {
		return "", "", nil, "", err
	}
	defer sConn.Close()

	srcCols, err := tableColumns(ctx, sConn, "conversation_summaries")
	if err != nil || len(srcCols) == 0 {
		return "", "", nil, "", fmt.Errorf("read desktop summary schema: %v", err)
	}

	selectSQL := fmt.Sprintf("SELECT %s FROM conversation_summaries WHERE conversation_id = ?", strings.Join(srcCols, ","))
	row := sConn.QueryRowContext(ctx, selectSQL, cid)
	vals := make([]any, len(srcCols))
	ptrs := make([]any, len(srcCols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := row.Scan(ptrs...); err != nil {
		return "", "", nil, "", fmt.Errorf("summary row not found: %w", err)
	}

	colIndex := make(map[string]int, len(srcCols))
	for i, c := range srcCols {
		colIndex[c] = i
	}
	if idx, ok := colIndex["title"]; ok {
		title = asString(vals[idx])
	}
	if idx, ok := colIndex["project_id"]; ok {
		projID = asString(vals[idx])
	}
	if idx, ok := colIndex["workspace_uris"]; ok {
		workspaces = decodeWorkspaceURIs(asString(vals[idx]))
	}
	if idx, ok := colIndex["app_data_dir"]; ok {
		vals[idx] = cliDir
	}

	dConn, err := sql.Open("sqlite", sqliteReadWriteDSN(dstSum))
	if err != nil {
		return title, projID, workspaces, "", err
	}
	defer dConn.Close()

	dstCols, err := tableColumns(ctx, dConn, "conversation_summaries")
	if err != nil || len(dstCols) == 0 {
		// CLI DB not initialized yet; create compatible minimal table so agy conversations list works.
		var createDDL sql.NullString
		_ = sConn.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='conversation_summaries'").Scan(&createDDL)
		if !createDDL.Valid || createDDL.String == "" {
			return title, projID, workspaces, "", fmt.Errorf("cli conversation_summaries table missing")
		}
		if _, err := dConn.ExecContext(ctx, createDDL.String); err != nil {
			return title, projID, workspaces, "", fmt.Errorf("init cli summary table: %w", err)
		}
		dstCols = srcCols
	}

	dstSet := make(map[string]struct{}, len(dstCols))
	for _, c := range dstCols {
		dstSet[c] = struct{}{}
	}
	var commonCols []string
	var insertVals []any
	var placeholders []string
	for _, c := range srcCols {
		if _, ok := dstSet[c]; ok {
			commonCols = append(commonCols, c)
			insertVals = append(insertVals, vals[colIndex[c]])
			placeholders = append(placeholders, "?")
		}
	}

	insSQL := fmt.Sprintf(
		"INSERT OR REPLACE INTO conversation_summaries (%s) VALUES (%s)",
		strings.Join(commonCols, ","),
		strings.Join(placeholders, ","),
	)
	if _, err := dConn.ExecContext(ctx, insSQL, insertVals...); err != nil {
		return title, projID, workspaces, "", fmt.Errorf("insert cli summary: %w", err)
	}
	return title, projID, workspaces, "cloned into CLI and registered in conversation_summaries.db", nil
}

func tableColumns(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		if sqlColRegex.MatchString(name) {
			cols = append(cols, name)
		}
	}
	return cols, rows.Err()
}

func sqliteFileURI(path string) string {
	slash := filepath.ToSlash(filepath.Clean(path))
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return "file://" + (&url.URL{Path: slash}).EscapedPath()
}

func sqliteReadOnlyDSN(path string) string {
	return sqliteFileURI(path) + "?mode=ro&_pragma=busy_timeout(3000)"
}

func sqliteReadWriteDSN(path string) string {
	return sqliteFileURI(path) + "?_pragma=busy_timeout(3000)"
}

func decodeWorkspaceURIs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var uris []string
	if err := json.Unmarshal([]byte(raw), &uris); err != nil {
		return nil
	}
	out := make([]string, 0, len(uris))
	for _, u := range uris {
		if u != "" {
			out = append(out, decodeFileURI(u))
		}
	}
	return out
}

func copyDirClean(srcDir, dstDir string) (int, error) {
	if err := os.RemoveAll(dstDir); err != nil {
		return 0, err
	}
	copied := 0
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := copyFile(path, target); err != nil {
			return err
		}
		copied++
		return nil
	})
	return copied, err
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	default:
		if t == nil {
			return ""
		}
		return fmt.Sprintf("%v", t)
	}
}

func truncateText(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
