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
	Project string `json:"project,omitempty" jsonschema:"Optional Antigravity project ID or name."`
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
		Name:        "agy_run",
		Description: "Run a non-interactive Antigravity CLI task (agy -p) with optional execution mode (plan/accept-edits/auto), optional turbo (--dangerously-skip-permissions), project/conversation routing, and hybrid sync/async return.",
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
		Description: "List saved Antigravity conversations scoped to a workspace or project.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in conversationsListInput) (*mcp.CallToolResult, agy.SimpleOutput, error) {
		start := time.Now()
		res, err := mgr.ListConversations(ctx, in.Workdir, in.Project)
		if err != nil {
			recordAudit(ctx, aud, "agy_conversations_list", "", in.Workdir, in.Project, "", false, 1, start, "failed", err)
			return nil, agy.SimpleOutput{}, err
		}
		recordAudit(ctx, aud, "agy_conversations_list", "", in.Workdir, in.Project, "", false, res.ExitCode, start, "listed", errOrNil(res.Error))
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
