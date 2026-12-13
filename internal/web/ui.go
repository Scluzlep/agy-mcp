package web

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Scluzlep/agy-mcp/internal/agy"
	"github.com/Scluzlep/agy-mcp/internal/audit"
	"github.com/Scluzlep/agy-mcp/internal/auth"
	"github.com/Scluzlep/agy-mcp/internal/config"
)

// Handler serves the built-in Web Console behind the auth middleware.
type Handler struct {
	cfg  config.Config
	mgr  *agy.Manager
	aud  *audit.Logger
	auth *auth.Verifier
}

// NewHandler creates a Web Console Handler.
func NewHandler(cfg config.Config, mgr *agy.Manager, aud *audit.Logger, verifier *auth.Verifier) *Handler {
	return &Handler{
		cfg:  cfg,
		mgr:  mgr,
		aud:  aud,
		auth: verifier,
	}
}

// Register mounts Web Console routes onto mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", h.handleHome)
	mux.HandleFunc("POST /ui/cli/control", h.handleCLIControl)
	mux.HandleFunc("POST /ui/tasks/run", h.handleTaskRun)
	mux.HandleFunc("POST /ui/tasks/cancel", h.handleTaskCancel)
}

type pageData struct {
	AuthSummary string
	Actor       string
	Status      agy.CLIConfigSummary
	Projects    []agy.ProjectInfo
	Tasks       []agy.TaskStatus
	Notice      string
	ErrorMsg    string
	AllowTurbo  bool
	DefaultDir  string
	DefaultMode string
}

func (h *Handler) handleHome(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFromContext(r.Context())
	status := h.mgr.CLIStatus(r.Context())
	projects, _ := h.mgr.ListProjects("")
	tasks := h.mgr.ListTasks()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'")
	if err := uiTmpl.Execute(w, pageData{
		AuthSummary: h.auth.AuthSummary(),
		Actor:       id.Actor(),
		Status:      status,
		Projects:    projects,
		Tasks:       tasks,
		Notice:      strings.TrimSpace(r.URL.Query().Get("notice")),
		ErrorMsg:    strings.TrimSpace(r.URL.Query().Get("error")),
		AllowTurbo:  h.cfg.AllowTurbo,
		DefaultDir:  h.cfg.DefaultWorkdir,
		DefaultMode: h.cfg.DefaultMode,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) handleCLIControl(w http.ResponseWriter, r *http.Request) {
	if !isSameOriginPOST(r) {
		http.Error(w, "Forbidden: cross-origin form submission rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectQuery(w, r, "error", err.Error())
		return
	}
	action := strings.TrimSpace(r.FormValue("action"))
	target := strings.TrimSpace(r.FormValue("target"))
	pid := 0
	if p := strings.TrimSpace(r.FormValue("pid")); p != "" {
		pid, _ = strconv.Atoi(p)
	}

	start := time.Now()
	id, _ := auth.IdentityFromContext(r.Context())
	res, err := h.mgr.CLIControl(r.Context(), agy.ControlRequest{Action: action, Target: target, PID: pid})
	if err != nil {
		h.aud.Log(audit.Entry{Actor: id.Actor(), ActorKind: id.Kind, Tool: "ui_cli_control", ExitCode: 1, DurationMs: time.Since(start).Milliseconds(), Error: err.Error()})
		redirectQuery(w, r, "error", err.Error())
		return
	}
	exit := 0
	if !res.Success {
		exit = 1
	}
	h.aud.Log(audit.Entry{Actor: id.Actor(), ActorKind: id.Kind, Tool: "ui_cli_control", ExitCode: exit, DurationMs: time.Since(start).Milliseconds(), Summary: fmt.Sprintf("%s %s", res.Action, res.Target), Error: res.Error})
	if !res.Success {
		redirectQuery(w, r, "error", res.Output)
		return
	}
	redirectQuery(w, r, "notice", res.Output)
}

func (h *Handler) handleTaskRun(w http.ResponseWriter, r *http.Request) {
	if !isSameOriginPOST(r) {
		http.Error(w, "Forbidden: cross-origin form submission rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectQuery(w, r, "error", err.Error())
		return
	}
	id, _ := auth.IdentityFromContext(r.Context())
	turbo := r.FormValue("turbo") == "true" || r.FormValue("turbo") == "on"
	async := r.FormValue("async") == "true" || r.FormValue("async") == "on"
	newProj := r.FormValue("new_project") == "true" || r.FormValue("new_project") == "on"
	syncWait := 15
	req := agy.RunRequest{
		Prompt:      strings.TrimSpace(r.FormValue("prompt")),
		Workdir:     strings.TrimSpace(r.FormValue("workdir")),
		Project:     strings.TrimSpace(r.FormValue("project")),
		NewProject:  newProj,
		Mode:        strings.TrimSpace(r.FormValue("mode")),
		Model:       strings.TrimSpace(r.FormValue("model")),
		Turbo:       turbo,
		Async:       async,
		SyncWaitSec: &syncWait,
	}

	start := time.Now()
	res, err := h.mgr.Start(r.Context(), id.Actor(), req)
	if err != nil {
		h.aud.Log(audit.Entry{Actor: id.Actor(), ActorKind: id.Kind, Tool: "ui_task_run", Workdir: req.Workdir, Project: req.Project, Mode: req.Mode, Turbo: req.Turbo, ExitCode: 1, DurationMs: time.Since(start).Milliseconds(), Error: err.Error()})
		redirectQuery(w, r, "error", err.Error())
		return
	}
	h.aud.Log(audit.Entry{Actor: id.Actor(), ActorKind: id.Kind, Tool: "ui_task_run", TaskID: res.TaskID, Workdir: res.Workdir, Project: res.Project, Mode: res.Mode, Turbo: res.Turbo, ExitCode: res.ExitCode, DurationMs: time.Since(start).Milliseconds(), Summary: "status=" + res.Status, Error: res.Error})
	redirectQuery(w, r, "notice", fmt.Sprintf("Task %s status: %s", res.TaskID, res.Status))
}

func (h *Handler) handleTaskCancel(w http.ResponseWriter, r *http.Request) {
	if !isSameOriginPOST(r) {
		http.Error(w, "Forbidden: cross-origin form submission rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectQuery(w, r, "error", err.Error())
		return
	}
	taskID := strings.TrimSpace(r.FormValue("task_id"))
	id, _ := auth.IdentityFromContext(r.Context())
	start := time.Now()
	res, err := h.mgr.Cancel(taskID)
	if err != nil {
		h.aud.Log(audit.Entry{Actor: id.Actor(), ActorKind: id.Kind, Tool: "ui_task_cancel", TaskID: taskID, ExitCode: 1, DurationMs: time.Since(start).Milliseconds(), Error: err.Error()})
		redirectQuery(w, r, "error", err.Error())
		return
	}
	h.aud.Log(audit.Entry{Actor: id.Actor(), ActorKind: id.Kind, Tool: "ui_task_cancel", TaskID: res.TaskID, DurationMs: time.Since(start).Milliseconds(), Summary: "canceled"})
	redirectQuery(w, r, "notice", fmt.Sprintf("Task %s canceled", res.TaskID))
}

func isSameOriginPOST(r *http.Request) bool {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

func redirectQuery(w http.ResponseWriter, r *http.Request, key, val string) {
	http.Redirect(w, r, "/?"+key+"="+url.QueryEscape(val), http.StatusSeeOther)
}

var uiTmpl = template.Must(template.New("ui").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>AgyMCP Console</title>
<style>
  :root { color-scheme: light dark; --bg: #0f172a; --card: #1e293b; --border: #334155; --text: #e2e8f0; --muted: #94a3b8; --accent: #38bdf8; --ok: #22c55e; --warn: #f59e0b; --err: #ef4444; }
  @media (prefers-color-scheme: light) { :root { --bg: #f8fafc; --card: #ffffff; --border: #e2e8f0; --text: #0f172a; --muted: #64748b; --accent: #0284c7; } }
  * { box-sizing: border-box; }
  body { margin: 0; font-family: ui-sans-serif, system-ui, -apple-system, sans-serif; background: var(--bg); color: var(--text); line-height: 1.5; }
  .wrap { max-width: 1120px; margin: 0 auto; padding: 24px 16px 48px; }
  .header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 12px; margin-bottom: 20px; }
  .title { font-size: 22px; font-weight: 700; margin: 0; }
  .meta { font-size: 13px; color: var(--muted); }
  .card { background: var(--card); border: 1px solid var(--border); border-radius: 10px; padding: 16px; margin-bottom: 20px; overflow-x: auto; }
  .badge { display: inline-block; padding: 2px 8px; border-radius: 999px; border: 1px solid var(--border); font-size: 12px; margin-right: 4px; }
  .badge.ok { border-color: var(--ok); color: var(--ok); }
  .badge.warn { border-color: var(--warn); color: var(--warn); }
  .badge.err { border-color: var(--err); color: var(--err); }
  .alert { padding: 10px 14px; border-radius: 8px; margin-bottom: 16px; font-size: 14px; border: 1px solid var(--border); }
  .alert.ok { border-color: var(--ok); }
  .alert.err { border-color: var(--err); }
  .actions { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  button, .btn { cursor: pointer; font: inherit; font-size: 13px; padding: 6px 12px; border-radius: 6px; border: 1px solid var(--border); background: transparent; color: var(--text); text-decoration: none; }
  button.primary { background: var(--accent); color: #fff; border-color: transparent; }
  button.danger { border-color: var(--err); color: var(--err); }
  table { width: 100%; border-collapse: collapse; font-size: 14px; }
  th, td { text-align: left; padding: 10px 8px; border-bottom: 1px solid var(--border); vertical-align: top; }
  th { color: var(--muted); font-weight: 600; font-size: 12px; text-transform: uppercase; letter-spacing: .04em; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  label { display: block; font-size: 12px; color: var(--muted); margin-bottom: 4px; }
  input, select, textarea { width: 100%; padding: 8px 10px; border-radius: 6px; border: 1px solid var(--border); background: var(--bg); color: var(--text); font: inherit; font-size: 14px; }
  textarea { min-height: 76px; resize: vertical; }
  pre { white-space: pre-wrap; word-break: break-word; background: var(--bg); padding: 8px; border-radius: 6px; border: 1px solid var(--border); font-size: 12px; max-height: 220px; overflow: auto; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; }
</style>
</head>
<body>
<div class="wrap">
  <div class="header">
    <div>
      <h1 class="title">AgyMCP Console</h1>
      <div class="meta">MCP Endpoint: <code>/mcp</code> &middot; Auth: <strong>{{.AuthSummary}}</strong> &middot; Actor: <code>{{.Actor}}</code></div>
    </div>
    <div><a class="btn" href="/">Refresh</a></div>
  </div>

  {{if .Notice}}<div class="alert ok">{{.Notice}}</div>{{end}}
  {{if .ErrorMsg}}<div class="alert err">{{.ErrorMsg}}</div>{{end}}

  <div class="card">
    <h2 style="margin-top:0;font-size:16px;">Antigravity CLI Status &amp; Lifecycle</h2>
    <div style="margin-bottom:12px;">
      {{if .Status.Installed}}<span class="badge ok">agy {{.Status.Version}}</span>{{else}}<span class="badge err">agy missing</span>{{end}}
      <span class="badge">remote-control: {{.Status.RemoteControlStatus}}</span>
      <span class="badge">running procs: {{len .Status.RunningProcesses}}</span>
      <span class="badge">active tasks: {{.Status.ActiveManagedTasks}}</span>
      <span class="badge">projects: {{len .Projects}}</span>
      {{if .AllowTurbo}}<span class="badge warn">turbo: allowed</span>{{else}}<span class="badge">turbo: disabled</span>{{end}}
    </div>
    <div class="meta" style="margin-bottom:12px;">
      Binary: <code>{{.Status.BinPath}}</code>
      {{if .Status.RemoteControlOutput}}<br>Remote Control: <code>{{.Status.RemoteControlOutput}}</code>{{end}}
      {{if .Status.Error}}<br>Error: <span style="color:var(--err);">{{.Status.Error}}</span>{{end}}
    </div>
    <div class="actions">
      <form method="post" action="/ui/cli/control">
        <input type="hidden" name="action" value="start">
        <input type="hidden" name="target" value="remote-control">
        <button class="primary" type="submit">Start Remote-Control</button>
      </form>
      <form method="post" action="/ui/cli/control">
        <input type="hidden" name="action" value="restart">
        <input type="hidden" name="target" value="remote-control">
        <button type="submit">Restart Remote-Control</button>
      </form>
      <form method="post" action="/ui/cli/control">
        <input type="hidden" name="action" value="stop">
        <input type="hidden" name="target" value="remote-control">
        <button class="danger" type="submit">Stop Remote-Control</button>
      </form>
      <form method="post" action="/ui/cli/control" onsubmit="return confirm('Stop all managed tasks, remote-control, and running agy CLI processes?')">
        <input type="hidden" name="action" value="stop">
        <input type="hidden" name="target" value="all">
        <button class="danger" type="submit">Stop All agy Processes</button>
      </form>
    </div>

    {{if .Status.RunningProcesses}}
    <table style="margin-top:14px;">
      <thead><tr><th>PID</th><th>Process</th><th>Command Line</th><th>Action</th></tr></thead>
      <tbody>
        {{range .Status.RunningProcesses}}
        <tr>
          <td><code>{{.PID}}</code></td>
          <td>{{.Name}}</td>
          <td><code>{{.CommandLine}}</code></td>
          <td>
            <form method="post" action="/ui/cli/control" onsubmit="return confirm('Terminate agy PID {{.PID}}?')">
              <input type="hidden" name="action" value="stop">
              <input type="hidden" name="target" value="pid">
              <input type="hidden" name="pid" value="{{.PID}}">
              <button class="danger" type="submit">Kill PID</button>
            </form>
          </td>
        </tr>
        {{end}}
      </tbody>
    </table>
    {{end}}
  </div>

  <div class="card">
    <h2 style="margin-top:0;font-size:16px;">Run Prompt via agy CLI</h2>
    <form method="post" action="/ui/tasks/run">
      <div class="grid">
        <div>
          <label>Workdir</label>
          <input name="workdir" value="{{.DefaultDir}}" placeholder="/path/to/workspace">
        </div>
        <div>
          <label>Project (optional)</label>
          <input name="project" placeholder="project-id or name">
        </div>
        <div>
          <label>Mode</label>
          <select name="mode">
            <option value="" {{if eq .DefaultMode ""}}selected{{end}}>default</option>
            <option value="plan" {{if eq .DefaultMode "plan"}}selected{{end}}>plan (read-only)</option>
            <option value="accept-edits" {{if eq .DefaultMode "accept-edits"}}selected{{end}}>accept-edits</option>
            <option value="auto" {{if eq .DefaultMode "auto"}}selected{{end}}>auto (sandbox)</option>
          </select>
        </div>
        <div>
          <label>Model (optional)</label>
          <input name="model" placeholder="default">
        </div>
      </div>
      <div style="margin-top:12px;">
        <label>Prompt *</label>
        <textarea name="prompt" required placeholder="Describe the task for agy..."></textarea>
      </div>
      <div class="actions" style="margin-top:12px;">
        <label style="display:flex;align-items:center;gap:6px;margin:0;color:var(--text);">
          <input type="checkbox" name="async" value="true" style="width:auto;" checked> Run in background (async)
        </label>
        <label style="display:flex;align-items:center;gap:6px;margin:0;color:var(--text);">
          <input type="checkbox" name="new_project" value="true" style="width:auto;"> New Project (--new-project)
        </label>
        {{if .AllowTurbo}}
        <label style="display:flex;align-items:center;gap:6px;margin:0;color:var(--warn);">
          <input type="checkbox" name="turbo" value="true" style="width:auto;"> Turbo (--dangerously-skip-permissions)
        </label>
        {{end}}
        <button class="primary" type="submit">Run Task</button>
      </div>
    </form>
  </div>

  {{if .Projects}}
  <div class="card">
    <details>
      <summary style="cursor:pointer;font-weight:600;font-size:15px;">Saved Antigravity Projects ({{len .Projects}})</summary>
      <table style="margin-top:10px;">
        <thead><tr><th>Name</th><th>Project ID</th><th>Folders</th></tr></thead>
        <tbody>
          {{range .Projects}}
          <tr>
            <td><strong>{{.Name}}</strong></td>
            <td><code>{{.ID}}</code></td>
            <td>{{range .Folders}}<code>{{.}}</code><br>{{end}}</td>
          </tr>
          {{end}}
        </tbody>
      </table>
    </details>
  </div>
  {{end}}

  <div class="card">
    <h2 style="margin-top:0;font-size:16px;">Managed Tasks ({{len .Tasks}})</h2>
    <table>
      <thead>
        <tr>
          <th>Task ID / Actor</th>
          <th>Status / Flags</th>
          <th>Workdir / Duration</th>
          <th>Output</th>
          <th>Actions</th>
        </tr>
      </thead>
      <tbody>
        {{range .Tasks}}
        <tr>
          <td><code>{{.TaskID}}</code><br><span class="meta">{{.Actor}} &middot; {{.StartedAt}}</span></td>
          <td>
            <span class="badge">{{.Status}}</span>
            {{if .Mode}}<span class="badge">{{.Mode}}</span>{{end}}
            {{if .Turbo}}<span class="badge warn">turbo</span>{{end}}
            {{if .ConversationID}}<br><code>conv: {{.ConversationID}}</code>{{end}}
          </td>
          <td><code>{{.Workdir}}</code><br><span class="meta">{{.DurationMs}} ms &middot; exit {{.ExitCode}}</span></td>
          <td style="max-width:420px;">
            {{if .ResultText}}<details><summary>Result</summary><pre>{{.ResultText}}</pre></details>{{end}}
            {{if .Stderr}}<details><summary>Stderr</summary><pre>{{.Stderr}}</pre></details>{{end}}
            {{if .Error}}<div style="color:var(--err);font-size:12px;">{{.Error}}</div>{{end}}
          </td>
          <td>
            {{if eq .Status "running"}}
            <form method="post" action="/ui/tasks/cancel">
              <input type="hidden" name="task_id" value="{{.TaskID}}">
              <button class="danger" type="submit">Cancel</button>
            </form>
            {{end}}
          </td>
        </tr>
        {{else}}
        <tr><td colspan="5" class="meta">No tasks executed yet.</td></tr>
        {{end}}
      </tbody>
    </table>
  </div>
</div>
</body>
</html>
`))
