package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Scluzlep/agy-mcp/internal/agy"
	"github.com/Scluzlep/agy-mcp/internal/audit"
	"github.com/Scluzlep/agy-mcp/internal/auth"
)

func boolPtr(v bool) *bool { return &v }

// New creates the MCP server with all agy tools and returns its Streamable HTTP handler.
func New(version string, mgr *agy.Manager, aud *audit.Logger) (*mcp.Server, http.Handler) {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "agy-mcp",
		Title:   "Antigravity CLI MCP",
		Version: version,
	}, nil)

	registerTools(srv, mgr, aud)

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	return srv, handler
}

type emptyInput struct{}

type taskStatusInput struct {
	TaskID string `json:"task_id,omitempty" jsonschema:"Task ID returned by agy_run; omit to list recent tasks."`
}

type taskStatusOutput struct {
	Task  *agy.TaskStatus  `json:"task,omitempty"`
	Count int              `json:"count,omitempty"`
	Tasks []agy.TaskStatus `json:"tasks,omitempty"`
}

type taskCancelInput struct {
	TaskID string `json:"task_id" jsonschema:"Running task ID to terminate."`
}

type conversationsListInput struct {
	Workdir string `json:"workdir,omitempty" jsonschema:"Optional workspace directory to scope listed conversations."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum conversations to show (default 20, max 500)."`
	Sort    string `json:"sort,omitempty" jsonschema:"Sort order: age or size."`
}

type projectsListInput struct {
	Query string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matching project ID, name, or folder path."`
}

type projectsListOutput struct {
	Count    int               `json:"count"`
	Projects []agy.ProjectInfo `json:"projects"`
}

type workspaceListInput struct {
	Dir string `json:"dir,omitempty" jsonschema:"Optional root directory to browse (defaults to AGY_DEFAULT_WORKDIR or first AGY_ALLOWED_DIRS)."`
}

type workspaceListOutput struct {
	Root        string               `json:"root"`
	Count       int                  `json:"count"`
	Directories []agy.WorkspaceEntry `json:"directories"`
}

type changelogInput struct {
	MaxLines int `json:"max_lines,omitempty" jsonschema:"Maximum changelog lines to return (default 200)."`
}

type desktopConversationsListInput struct {
	Query     string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matching conversation ID, title, preview, or workspace URI."`
	ProjectID string `json:"project_id,omitempty" jsonschema:"Optional Antigravity project ID filter."`
	Limit     int    `json:"limit,omitempty" jsonschema:"Maximum desktop conversations to return (default 20, max 200)."`
}

type desktopConversationsListOutput struct {
	Count         int                           `json:"count"`
	Conversations []agy.DesktopConversationInfo `json:"conversations"`
}

type desktopConversationImportInput struct {
	ConversationID string `json:"conversation_id" jsonschema:"Desktop conversation ID to safely clone into the CLI store for resuming via agy_run."`
	Overwrite      bool   `json:"overwrite,omitempty" jsonschema:"If true, overwrite an existing CLI clone with the same ID."`
}

func registerTools(srv *mcp.Server, mgr *agy.Manager, aud *audit.Logger) {
	readOnly := &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
	destructive := &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(false),
	}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_cli_status",
		Description: "Check agy CLI binary, version, remote-control daemon status, running agy processes, and active managed tasks.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, agy.CLIConfigSummary, error) {
		start := time.Now()
		res := mgr.CLIStatus(ctx)
		recordAudit(ctx, aud, "agy_cli_status", "", "", "", "", false, 0, start, fmt.Sprintf("installed=%v rc=%s procs=%d", res.Installed, res.RemoteControlStatus, len(res.RunningProcesses)), errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_cli_control",
		Description: "Inspect, start, stop, or restart the agy remote-control daemon, managed agy_run tasks, or running agy CLI processes.",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in agy.ControlRequest) (*mcp.CallToolResult, agy.ControlResult, error) {
		start := time.Now()
		res, err := mgr.CLIControl(ctx, in)
		if err != nil {
			recordAudit(ctx, aud, "agy_cli_control", "", "", "", "", false, 1, start, fmt.Sprintf("%s %s", in.Action, in.Target), err)
			return nil, agy.ControlResult{}, err
		}
		exit := 0
		if !res.Success {
			exit = 1
		}
		recordAudit(ctx, aud, "agy_cli_control", "", "", "", "", false, exit, start, fmt.Sprintf("%s %s", res.Action, res.Target), errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_usage",
		Description: "Query current account quota remaining and reset times (Gemini and Claude/GPT buckets) via `agy usage --json`.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, agy.UsageOutput, error) {
		start := time.Now()
		res, err := mgr.Usage(ctx)
		if err != nil {
			recordAudit(ctx, aud, "agy_usage", "", "", "", "", false, 1, start, "failed", err)
			return nil, agy.UsageOutput{}, err
		}
		recordAudit(ctx, aud, "agy_usage", "", "", "", "", false, res.ExitCode, start, "queried", errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_update",
		Description: "Update the installed agy CLI binary to the latest version via `agy update`.",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, agy.UpdateOutput, error) {
		start := time.Now()
		res, err := mgr.UpdateCLI(ctx)
		if err != nil {
			recordAudit(ctx, aud, "agy_update", "", "", "", "", false, 1, start, "failed", err)
			return nil, agy.UpdateOutput{}, err
		}
		recordAudit(ctx, aud, "agy_update", "", "", "", "", false, res.ExitCode, start, fmt.Sprintf("%s -> %s", res.VersionBefore, res.VersionAfter), errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_changelog",
		Description: "Read Antigravity CLI changelog and release notes via `agy changelog`.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in changelogInput) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.Changelog(ctx, in.MaxLines)
		if err != nil {
			recordAudit(ctx, aud, "agy_changelog", "", "", "", "", false, 1, start, "failed", err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_changelog", "", "", "", "", false, res.ExitCode, start, "fetched", errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_projects_list",
		Description: "List Antigravity Projects stored in local config (~/.gemini/config/projects/*.json), including ID, name, and bound folder paths.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectsListInput) (*mcp.CallToolResult, projectsListOutput, error) {
		start := time.Now()
		list, err := mgr.ListProjects(in.Query)
		if err != nil {
			recordAudit(ctx, aud, "agy_projects_list", "", "", "", "", false, 1, start, "failed", err)
			return nil, projectsListOutput{}, err
		}
		recordAudit(ctx, aud, "agy_projects_list", "", "", "", "", false, 0, start, fmt.Sprintf("count=%d query=%q", len(list), in.Query), nil)
		return nil, projectsListOutput{Count: len(list), Projects: list}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_project_create",
		Description: "Create and register a new Antigravity Project in local config with bound workspace folder(s).",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in agy.CreateProjectRequest) (*mcp.CallToolResult, agy.ProjectInfo, error) {
		start := time.Now()
		proj, err := mgr.CreateProject(in)
		if err != nil {
			recordAudit(ctx, aud, "agy_project_create", "", "", in.Name, "", false, 1, start, "failed", err)
			return nil, agy.ProjectInfo{}, err
		}
		recordAudit(ctx, aud, "agy_project_create", "", strings.Join(proj.Folders, ";"), proj.Name, "", false, 0, start, "created id="+proj.ID, nil)
		return nil, proj, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_workspace_list",
		Description: "List project subdirectories inside a workspace root (marking Git repositories).",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceListInput) (*mcp.CallToolResult, workspaceListOutput, error) {
		start := time.Now()
		root, dirs, err := mgr.ListWorkspaces(in.Dir)
		if err != nil {
			recordAudit(ctx, aud, "agy_workspace_list", "", in.Dir, "", "", false, 1, start, "failed", err)
			return nil, workspaceListOutput{}, err
		}
		recordAudit(ctx, aud, "agy_workspace_list", "", root, "", "", false, 0, start, fmt.Sprintf("count=%d", len(dirs)), nil)
		return nil, workspaceListOutput{Root: root, Count: len(dirs), Directories: dirs}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_run",
		Description: "Run a non-interactive Antigravity CLI task (agy -p) with optional mode (plan/accept-edits/auto), optional turbo (--dangerously-skip-permissions), project/new_project/remote_agent/sandbox/json_schema/conversation routing, and hybrid sync/async return.",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in agy.RunRequest) (*mcp.CallToolResult, agy.TaskStatus, error) {
		start := time.Now()
		id, _ := auth.IdentityFromContext(ctx)
		res, err := mgr.Start(ctx, id.Actor(), in)
		if err != nil {
			recordAudit(ctx, aud, "agy_run", "", in.Workdir, in.Project, in.Mode, in.Turbo, 1, start, "rejected", err)
			return nil, agy.TaskStatus{}, err
		}
		recordAudit(ctx, aud, "agy_run", res.TaskID, res.Workdir, res.Project, res.Mode, res.Turbo, res.ExitCode, start, "status="+res.Status, errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_task_status",
		Description: "Query the status and output of a specific agy_run task by task_id, or list recent tasks when omitted.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskStatusInput) (*mcp.CallToolResult, taskStatusOutput, error) {
		start := time.Now()
		taskID := strings.TrimSpace(in.TaskID)
		if taskID != "" {
			t, ok := mgr.GetTask(taskID)
			if !ok {
				err := fmt.Errorf("task %q not found", taskID)
				recordAudit(ctx, aud, "agy_task_status", taskID, "", "", "", false, 1, start, "not_found", err)
				return nil, taskStatusOutput{}, err
			}
			recordAudit(ctx, aud, "agy_task_status", taskID, t.Workdir, t.Project, t.Mode, t.Turbo, t.ExitCode, start, "status="+t.Status, nil)
			return nil, taskStatusOutput{Task: &t}, nil
		}
		list := mgr.ListTasks()
		recordAudit(ctx, aud, "agy_task_status", "", "", "", "", false, 0, start, fmt.Sprintf("list count=%d", len(list)), nil)
		return nil, taskStatusOutput{Count: len(list), Tasks: list}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_task_cancel",
		Description: "Cancel a running background agy_run task and terminate its process tree.",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskCancelInput) (*mcp.CallToolResult, agy.TaskStatus, error) {
		start := time.Now()
		res, err := mgr.Cancel(strings.TrimSpace(in.TaskID))
		if err != nil {
			recordAudit(ctx, aud, "agy_task_cancel", in.TaskID, "", "", "", false, 1, start, "failed", err)
			return nil, agy.TaskStatus{}, err
		}
		recordAudit(ctx, aud, "agy_task_cancel", res.TaskID, res.Workdir, res.Project, res.Mode, res.Turbo, res.ExitCode, start, "canceled", nil)
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_conversations_list",
		Description: "List saved Antigravity conversations in a workspace directory (`agy conversations list --limit --sort`).",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in conversationsListInput) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.ListConversations(ctx, in.Workdir, in.Limit, in.Sort)
		if err != nil {
			recordAudit(ctx, aud, "agy_conversations_list", "", in.Workdir, "", "", false, 1, start, "failed", err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_conversations_list", "", in.Workdir, "", "", false, res.ExitCode, start, "listed", errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_conversations_maintain",
		Description: "Clean old/large conversations (`clean`) or compact idle conversations (`compact`) via `agy conversations` (supports dry_run).",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in agy.ConversationMaintainRequest) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.MaintainConversations(ctx, in)
		if err != nil {
			recordAudit(ctx, aud, "agy_conversations_maintain", "", in.Workdir, "", "", false, 1, start, in.Action, err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_conversations_maintain", "", in.Workdir, "", "", false, res.ExitCode, start, fmt.Sprintf("%s dry_run=%v", in.Action, in.DryRun), errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_models_list",
		Description: "List models available to the authenticated agy CLI account.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.ListModels(ctx)
		if err != nil {
			recordAudit(ctx, aud, "agy_models_list", "", "", "", "", false, 1, start, "failed", err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_models_list", "", "", "", "", false, res.ExitCode, start, "listed", errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_agents_list",
		Description: "List custom agents available to agy CLI.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.ListAgents(ctx)
		if err != nil {
			recordAudit(ctx, aud, "agy_agents_list", "", "", "", "", false, 1, start, "failed", err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_agents_list", "", "", "", "", false, res.ExitCode, start, "listed", errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_mcp_manage",
		Description: "List, add, remove, enable, or disable MCP servers configured inside agy CLI (`agy mcp`).",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in agy.MCPManageRequest) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.ManageMCP(ctx, in)
		if err != nil {
			recordAudit(ctx, aud, "agy_mcp_manage", "", "", "", "", false, 1, start, in.Action+" "+in.Name, err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_mcp_manage", "", "", "", "", false, res.ExitCode, start, in.Action+" "+in.Name, errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_plugin_manage",
		Description: "List, install, uninstall, enable, or disable plugins inside agy CLI (`agy plugin`).",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in agy.PluginManageRequest) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.ManagePlugin(ctx, in)
		if err != nil {
			recordAudit(ctx, aud, "agy_plugin_manage", "", "", "", "", false, 1, start, in.Action+" "+in.Target, err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_plugin_manage", "", "", "", "", false, res.ExitCode, start, in.Action+" "+in.Target, errOrNil(res.Error))
		return nil, res, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_desktop_conversations_list",
		Description: "Read-only list of saved Antigravity Desktop App conversations (~/.gemini/antigravity/conversation_summaries.db) so you can inspect and clone one into CLI.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in desktopConversationsListInput) (*mcp.CallToolResult, desktopConversationsListOutput, error) {
		start := time.Now()
		list, err := mgr.ListDesktopConversations(ctx, in.Query, in.ProjectID, in.Limit)
		if err != nil {
			recordAudit(ctx, aud, "agy_desktop_conversations_list", "", "", in.ProjectID, "", false, 1, start, "failed", err)
			return nil, desktopConversationsListOutput{}, err
		}
		recordAudit(ctx, aud, "agy_desktop_conversations_list", "", "", in.ProjectID, "", false, 0, start, fmt.Sprintf("count=%d query=%q", len(list), in.Query), nil)
		return nil, desktopConversationsListOutput{Count: len(list), Conversations: list}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "agy_desktop_conversation_import",
		Description: "Safely clone a Desktop App conversation (.db + brain artifacts + summary row) into the CLI store without locking or modifying the Desktop database, ready to resume via agy_run(conversation_id=...).",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in desktopConversationImportInput) (*mcp.CallToolResult, agy.ImportResult, error) {
		start := time.Now()
		res, err := mgr.ImportDesktopConversation(ctx, in.ConversationID, in.Overwrite)
		if err != nil {
			recordAudit(ctx, aud, "agy_desktop_conversation_import", in.ConversationID, "", "", "", false, 1, start, "failed", err)
			return nil, agy.ImportResult{}, err
		}
		recordAudit(ctx, aud, "agy_desktop_conversation_import", res.ConversationID, "", res.ProjectID, "", false, 0, start, fmt.Sprintf("cloned brain_files=%d", res.BrainFilesCopied), nil)
		return nil, res, nil
	})
}

func recordAudit(ctx context.Context, aud *audit.Logger, tool, taskID, workdir, project, mode string, turbo bool, exitCode int, start time.Time, summary string, err error) {
	id, _ := auth.IdentityFromContext(ctx)
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	aud.Log(audit.Entry{
		Actor:      id.Actor(),
		ActorKind:  id.Kind,
		Tool:       tool,
		TaskID:     taskID,
		Workdir:    workdir,
		Project:    project,
		Mode:       mode,
		Turbo:      turbo,
		ExitCode:   exitCode,
		DurationMs: time.Since(start).Milliseconds(),
		Summary:    summary,
		Error:      errStr,
	})
}

func errOrNil(s string) error {
	if s == "" {
		return nil
	}
	return fmt.Errorf("%s", s)
}
