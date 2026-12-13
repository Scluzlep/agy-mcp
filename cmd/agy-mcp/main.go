package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Scluzlep/agy-mcp/internal/agy"
	"github.com/Scluzlep/agy-mcp/internal/audit"
	"github.com/Scluzlep/agy-mcp/internal/auth"
	"github.com/Scluzlep/agy-mcp/internal/config"
	"github.com/Scluzlep/agy-mcp/internal/mcpserver"
	"github.com/Scluzlep/agy-mcp/internal/web"
	"github.com/Scluzlep/agy-mcp/internal/winservice"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "service":
			if err := handleServiceSubcommand(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			return
		case "task":
			if err := handleTaskSubcommand(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	envFile := flag.String("env-file", "", "Optional path to .env file")
	serviceName := flag.String("service-name", "AgyMCP", "Windows service name when running under SCM")
	hideConsole := flag.Bool("hide-console", false, "Detach console window on Windows")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	if *hideConsole {
		winservice.HideConsole()
	}

	isWinSvc, err := winservice.IsWindowsService()
	if err != nil {
		slog.Error("detect windows service failed", "err", err)
		os.Exit(1)
	}

	if isWinSvc {
		if err := winservice.Run(*serviceName, func(ctx context.Context) error {
			return runServer(ctx, *envFile)
		}); err != nil {
			slog.Error("windows service exited with error", "err", err)
			os.Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := runServer(ctx, *envFile); err != nil {
		slog.Error("server exited with error", "err", err)
		os.Exit(1)
	}
}

func runServer(ctx context.Context, envFile string) error {
	cfg, err := config.Load(envFile)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	aud, err := audit.NewLogger(cfg.AuditLogFile)
	if err != nil {
		return fmt.Errorf("init audit logger: %w", err)
	}

	verifier := auth.NewVerifier(auth.Options{
		TeamDomain:         cfg.TeamDomain,
		PolicyAUD:          cfg.PolicyAUD,
		AccessLocalDev:     cfg.AccessLocalDev,
		AllowServiceTokens: cfg.AccessAllowServiceTokens,
		BearerToken:        cfg.MCPBearerToken,
	})
	defer verifier.Close()

	taskCtx, taskCancel := context.WithCancel(ctx)
	defer taskCancel()

	mgr := agy.NewManager(taskCtx, cfg)
	_, mcpHandler := mcpserver.New(version, mgr, aud)
	uiHandler := web.NewHandler(cfg, mgr, aud, verifier)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/mcp/", mcpHandler)
	uiHandler.Register(mux)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           verifier.Middleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		binPath, _ := mgr.ResolveBin()
		slog.Info("agy-mcp listening",
			"version", version,
			"addr", cfg.ListenAddr,
			"auth", verifier.AuthSummary(),
			"agy_bin", binPath,
			"allow_turbo", cfg.AllowTurbo,
		)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutting down agy-mcp")
		taskCancel()
		mgr.CancelAllRunning()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		return nil
	}
}

func handleServiceSubcommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: agy-mcp service <install|uninstall|start|stop|restart|status> [flags]")
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("service "+action, flag.ContinueOnError)
	name := fs.String("name", "AgyMCP", "Windows service name")
	displayName := fs.String("display-name", "", "Windows service display name")
	envFile := fs.String("env-file", "", "Path to .env file passed to service")
	user := fs.String("user", "", "Service logon account (e.g. .\\YourUser); empty uses LocalSystem")
	password := fs.String("password", "", "Password for --user account")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	switch action {
	case "install":
		if err := winservice.Install(winservice.InstallOptions{
			Name:        *name,
			DisplayName: *displayName,
			EnvFile:     *envFile,
			User:        *user,
			Password:    *password,
		}); err != nil {
			return err
		}
		fmt.Printf("Service %q installed.\n", *name)
		if *user == "" {
			fmt.Println("Note: installed under LocalSystem. Because agy CLI login/keyring lives in a user profile, pass --user / --password or use `agy-mcp task install --highest` if agy fails to read user credentials under LocalSystem.")
		}
		return nil
	case "uninstall":
		if err := winservice.Uninstall(*name); err != nil {
			return err
		}
		fmt.Printf("Service %q uninstalled.\n", *name)
		return nil
	case "start":
		if err := winservice.Start(*name); err != nil {
			return err
		}
		fmt.Printf("Service %q started.\n", *name)
		return nil
	case "stop":
		if err := winservice.Stop(*name); err != nil {
			return err
		}
		fmt.Printf("Service %q stopped.\n", *name)
		return nil
	case "restart":
		if err := winservice.Restart(*name); err != nil {
			return err
		}
		fmt.Printf("Service %q restarted.\n", *name)
		return nil
	case "status":
		st, err := winservice.Status(*name)
		if err != nil {
			return err
		}
		fmt.Printf("name=%s installed=%v state=%s pid=%d start_type=%s account=%s\n",
			st.Name, st.Installed, st.State, st.PID, st.StartType, st.Account)
		return nil
	default:
		return fmt.Errorf("unknown service action %q (expected install, uninstall, start, stop, restart, or status)", action)
	}
}

func handleTaskSubcommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: agy-mcp task <install|uninstall|start|stop|status> [flags]")
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("task "+action, flag.ContinueOnError)
	name := fs.String("name", "AgyMCP", "Windows scheduled task name")
	envFile := fs.String("env-file", "", "Path to .env file passed to scheduled task")
	highest := fs.Bool("highest", false, "Run with highest privileges (Administrator)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	switch action {
	case "install":
		out, err := winservice.InstallScheduledTask(winservice.InstallOptions{
			Name:    *name,
			EnvFile: *envFile,
			Highest: *highest,
		})
		if err != nil {
			return err
		}
		fmt.Printf("Scheduled task %q installed (highest=%v): %s\n", *name, *highest, out)
		return nil
	case "uninstall", "start", "stop", "status":
		out, err := winservice.ManageScheduledTask(*name, action)
		if err != nil {
			return err
		}
		if out != "" {
			fmt.Println(out)
		}
		return nil
	default:
		return fmt.Errorf("unknown task action %q (expected install, uninstall, start, stop, or status)", action)
	}
}
