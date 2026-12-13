// Command minsh runs the MINSH MCP server over stdio.
//
// stdout carries MCP protocol data only; all diagnostics go to stderr.
package stdio

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"minsh/client/stdio/internal/config"
	"minsh/client/stdio/internal/server"
)

func Run() {
	for _, arg := range os.Args[1:] {
		if arg == "-c" {
			fmt.Fprintln(os.Stderr, "minsh: remote command execution is not supported; connect without a remote command")
			os.Exit(2)
		}
	}
	share := flag.String("read-only", "", "serve only the selected directory with the embedded read-only policy")
	workspace := flag.String("workspace", "",
		"fixed session project (default: $MINSH_WORKSPACE); when unset each tool call requires project")
	configPath := flag.String("config", os.Getenv("MINSH_CONFIG"), "operator-owned TOML policy configuration (default: $MINSH_CONFIG or ~/.config/minsh/minsh.toml)")
	configureMode := flag.Bool("configure", false, "create a configuration through interactive questions, then exit")
	backend := flag.String("backend", config.NewMinshConfig(*workspace).Backend,
		"execution backend metadata: auto, native, container, or vm")
	telemetryLog := flag.String("telemetry-log", config.NewMinshConfig(*workspace).TelemetryLog,
		"internal telemetry JSONL sink: off, stderr, or a file path")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "minsh: unexpected positional arguments")
		os.Exit(2)
	}
	if *share != "" {
		if *configureMode || *workspace != "" || !filepath.IsAbs(*share) || filepath.Clean(*share) == filepath.Dir(*share) {
			fmt.Fprintln(os.Stderr, "minsh: --read-only requires one absolute project directory")
			os.Exit(2)
		}
		cfg := config.NewMinshConfig(filepath.Dir(*share))
		cfg.TemporaryAccess = false
		cfg.TelemetryLog = "off"
		cfg.Policy = config.Policy{Default: config.Deny, Tools: map[string]config.Decision{
			"fs.list": config.Allow, "fs.read": config.Allow, "search.text": config.Allow,
			"image.read": config.Allow, "pdf.info": config.Allow, "pdf.read_pages": config.Allow,
		}}
		serve(cfg, filepath.Base(*share))
		return
	}
	if *configPath == "" {
		path, err := config.DefaultPath()
		if err == nil && !*configureMode {
			err = config.EnsureDefault(path)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "minsh: "+err.Error())
			os.Exit(1)
		}
		*configPath = path
	}
	if *configureMode {
		initial := *workspace
		if initial == "" {
			initial, _ = os.Getwd()
		}
		if err := configure(os.Stdin, os.Stdout, *configPath, initial); err != nil {
			fmt.Fprintln(os.Stderr, "minsh: "+err.Error())
			os.Exit(1)
		}
		return
	}
	project := *workspace
	if project == "" {
		project = os.Getenv("MINSH_WORKSPACE")
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "minsh: "+err.Error())
		os.Exit(1)
	}
	cfg.Backend = *backend
	cfg.TelemetryLog = *telemetryLog
	serve(cfg, project)
}

func serve(cfg config.MinshConfig, project string) {
	srv, err := server.New(cfg, project)
	if err != nil {
		fmt.Fprintln(os.Stderr, "minsh: "+err.Error())
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Run(ctx); err != nil && ctx.Err() == nil && !isCleanEOF(err) {
		fmt.Fprintln(os.Stderr, "minsh: "+err.Error())
		os.Exit(1)
	}
}

func isCleanEOF(err error) bool {
	return err == io.EOF || strings.Contains(err.Error(), "server is closing: EOF")
}
