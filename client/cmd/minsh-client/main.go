package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"minsh/client/internal/cli"
	"minsh/client/internal/config"
	"minsh/client/internal/doctor"
	"minsh/client/internal/lifecycle"
	"minsh/client/internal/onboarding"
	"minsh/client/internal/prompt"
	"minsh/client/internal/runtime"
	"minsh/client/internal/service"
	"minsh/client/internal/update"
	"minsh/client/internal/version"
	"minsh/client/internal/winservice"
	"minsh/client/stdio/shell"
)

type runner struct {
	client  *runtime.Client
	command cli.Command
}

const detachedChildEnv = "MINSH_CLIENT_DETACHED_CHILD"

func (r runner) Chmod(_ context.Context, mode, target string) error {
	p := r.client.Paths
	return config.Chmod(p.ConfigPath, p.StateDir, mode, target)
}

func (r runner) Init(ctx context.Context, options cli.InitOptions) error {
	warnDomainController()
	var input io.Reader
	var closer io.Closer
	if !options.NonInteractive {
		var err error
		input, closer, err = prompt.OpenInput()
		if err != nil {
			return fmt.Errorf("open console for onboarding: %w", err)
		}
		defer closer.Close()
	}
	err := onboarding.Initialize(r.client.Paths.ConfigPath, r.client.Paths.StateDir, onboarding.InitOptions{
		Share: options.Share, Endpoint: options.Endpoint, DeviceName: options.DeviceName, DeviceDescription: options.DeviceDescription,
		Supervisor: options.Supervisor, SupervisorSet: options.SupervisorSet, NonInteractive: options.NonInteractive,
		Force: options.Force, AddService: options.AddService, ServiceID: options.ServiceID, ServiceName: options.ServiceName,
		ServiceDescription: options.ServiceDescription, ServiceCommand: options.ServiceCommand, AllowTools: options.AllowTools,
	}, input, os.Stdout)
	if err == nil && !options.NonInteractive {
		if warning := service.CheckUserSession(ctx); warning != nil {
			fmt.Fprintln(os.Stderr, "Optional background service:", warning)
		}
	}
	return err
}

func (r runner) Login(ctx context.Context, newDevice bool) error {
	return r.client.Login(ctx, newDevice)
}

func (r runner) Run(ctx context.Context) error {
	if r.command.Detach && os.Getenv(detachedChildEnv) != "1" {
		return r.Start(ctx, true)
	}
	runtimeFn := func(ctx context.Context, output io.Writer) error { return r.runClient(ctx, output) }
	if os.Getenv(detachedChildEnv) != "1" {
		return lifecycle.RunForeground(ctx, runtimeFn, os.Stderr)
	}
	manager, err := lifecycle.New(lifecycle.Config{Command: []string{os.Args[0]}, Paths: lifecycle.NewPaths(r.client.Paths.StateDir)})
	if err != nil {
		return err
	}
	return lifecycle.RunDetached(ctx, manager, runtimeFn, os.Stderr)
}

func (r runner) runClient(ctx context.Context, output io.Writer) error {
	return r.client.Run(ctx, output)
}

func (r runner) Start(ctx context.Context, detach bool) error {
	if !detach {
		return lifecycle.RunForeground(ctx, func(ctx context.Context, output io.Writer) error { return r.runClient(ctx, output) }, os.Stderr)
	}
	startupTimeout := time.Duration(r.client.Config.ServiceStartupTimeoutSeconds * float64(time.Second))
	if startupTimeout <= 0 {
		startupTimeout = time.Second
	}
	manager, err := lifecycle.New(lifecycle.Config{
		Command: []string{os.Args[0], "--config", r.command.ConfigPath, "--state-dir", r.command.StateDir, "run"},
		Env:     map[string]string{detachedChildEnv: "1"}, Paths: lifecycle.NewPaths(r.client.Paths.StateDir),
		StartupTimeout: startupTimeout, StopTimeout: 5 * time.Second,
	})
	if err != nil {
		return err
	}
	pid, err := manager.StartDetached(ctx)
	if err == nil {
		fmt.Fprintf(os.Stderr, "started detached client %d\n", pid)
	}
	return err
}

func (r runner) Stop(ctx context.Context) error {
	manager, err := lifecycle.New(lifecycle.Config{Command: []string{os.Args[0]}, Paths: lifecycle.NewPaths(r.client.Paths.StateDir)})
	if err != nil {
		return err
	}
	_, err = manager.Stop(ctx)
	return err
}

func (r runner) Status(ctx context.Context) error {
	manager, err := lifecycle.New(lifecycle.Config{Command: []string{os.Args[0]}, Paths: lifecycle.NewPaths(r.client.Paths.StateDir)})
	if err != nil {
		return err
	}
	process, err := manager.Inspect(ctx)
	if err != nil {
		return err
	}
	if process.Running {
		fmt.Fprintf(os.Stdout, "Detached client: running (PID %d)\n", process.PID)
	} else if process.Stale {
		fmt.Fprintln(os.Stdout, "Detached client: stopped (stale PID file)")
	} else {
		fmt.Fprintln(os.Stdout, "Detached client: not running")
	}
	return r.Service(ctx, "status")
}

func (r runner) Doctor(ctx context.Context) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return err
	}
	return doctor.Run(ctx, r.client.Paths, executable, os.Stdout, r.command.CheckProviders)
}

func (r runner) Config(_ context.Context, operation string) error {
	value, err := config.LoadPrivate(r.client.Paths.ConfigPath)
	if err != nil {
		return fmt.Errorf("load client configuration: %w", err)
	}
	if operation == "validate" {
		if err := shell.ValidateConfig(value, r.client.Paths); err != nil {
			return err
		}
		if err := config.ValidatePrograms(value.Mounts); err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "Configuration is valid: %s\n", r.client.Paths.ConfigPath)
		return nil
	}
	formatted, err := config.Format(value, true)
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, formatted)
	return err
}

func (r runner) Service(ctx context.Context, operation string) error {
	serviceConfig := r.serviceConfig()
	switch operation {
	case "install":
		warnDomainController()
		serviceConfig.Account = r.command.ServiceAccount
		if _, err := config.LoadPrivate(r.client.Paths.ConfigPath); err != nil {
			return fmt.Errorf("load client configuration: %w", err)
		}
		if err := service.Install(ctx, serviceConfig); err != nil {
			return err
		}
		if serviceConfig.Account != "" {
			fmt.Fprintln(os.Stderr, "Service registered. Before starting, check service logon rights, private config and state permissions for the selected account. MINSH did not change file permissions.")
		}
		return nil
	case "uninstall":
		return service.Uninstall(ctx, serviceConfig)
	case "start":
		return service.Start(ctx, serviceConfig)
	case "stop":
		return service.Stop(ctx, serviceConfig)
	case "restart":
		return service.Restart(ctx, serviceConfig)
	case "status":
		state, err := service.Inspect(ctx, serviceConfig)
		service.PrintStatus(os.Stdout, serviceConfig.StateDir, state, err)
		return err
	default:
		return fmt.Errorf("unknown service operation %q", operation)
	}
}

func warnDomainController() {
	if winservice.DomainController() {
		fmt.Fprintln(os.Stderr, "Warning: this is a domain controller. Prefer a separate management host. Do not share an administrator profile or run MINSH as LocalSystem.")
	}
}

func (r runner) serviceConfig() service.Config {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.Abs(executable)
	}
	if err != nil {
		executable = os.Args[0]
	}
	return service.Config{Executable: executable, ConfigPath: r.client.Paths.ConfigPath, StateDir: r.client.Paths.StateDir}
}

func newClientForCommand(cmd cli.Command, options runtime.Options) (*runtime.Client, error) {
	switch cmd.Name {
	case "init", "chmod", "status", "doctor", "config", "stop":
		return runtime.NewControl(options), nil
	case "service":
		if !cmd.ServiceMode {
			return runtime.NewControl(options), nil
		}
	}
	return runtime.New(options)
}

//go:embed licenses.txt
var licenses string

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--resume-updated-service":
			if err := update.ResumeService(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "--version":
			fmt.Println("minsh", version.Identity())
			return
		case "--licenses":
			fmt.Print(licenses)
			return
		case "help", "-h", "--help":
			fmt.Println(`MINSH client
  minsh --version
  minsh --licenses
  minsh init --endpoint https://minsh.example.org [--share DIRECTORY]
    [--add-service --service-id ID --service-command /PATH --allow-tool TOOL]
  minsh login
  minsh run
  minsh service install|start|status|stop|restart|uninstall
  Windows service install requires --account 'NT SERVICE\minsh' or --account 'DOMAIN\name$' (managed account)
  minsh stdio
  minsh config show|validate
  minsh chmod +/-MODE MOUNT[/PATH]  (lrsip, reserved cwd, x for SERVICE.mcp/bin/TOOL)
  minsh doctor [--providers]
Global options before the command: --config FILE --state-dir DIRECTORY`)
			return
		}
	}
	cmd, err := cli.Parse(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	options := runtime.Options{ConfigPath: cmd.ConfigPath, StateDir: cmd.StateDir, Output: os.Stdout}
	if cmd.Name == "stdio" {
		engine, err := shell.Open(runtime.NewControl(options).Paths, "local")
		if err == nil {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			err = engine.Stdio(ctx)
			stop()
			engine.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	client, err := newClientForCommand(cmd, options)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := runner{client: client, command: cmd}
	if cmd.ServiceMode {
		cfg := winservice.Config{Name: service.Name, DisplayName: "MINSH Client", Description: "MINSH Client", Executable: r.serviceConfig().Executable, ConfigPath: client.Paths.ConfigPath, StateDir: client.Paths.StateDir}
		if err := winservice.Run(cfg, func(ctx context.Context) error { return r.runClient(ctx, os.Stderr) }); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := cli.Execute(ctx, os.Args[1:], r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, runtime.ErrTunnelCredentialsRejected) {
			os.Exit(service.CredentialsRejectedExitCode)
		}
		os.Exit(1)
	}
}
