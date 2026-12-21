// Package cli contains argument parsing and the command dispatch seam.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"runtime"
	"strconv"
	"strings"
)

type InitOptions struct {
	Share              string
	Endpoint           string
	DeviceName         string
	DeviceDescription  string
	Supervisor         bool
	SupervisorSet      bool
	NonInteractive     bool
	Force              bool
	AddService         bool
	ServiceID          string
	ServiceName        string
	ServiceDescription string
	ServiceCommand     []string
	AllowTools         []string
}

type Command struct {
	Mode, Target   string
	Name           string
	ConfigPath     string
	StateDir       string
	ServiceMode    bool
	CheckProviders bool
	Detach         bool
	NewDevice      bool
	Service        string
	ServiceAccount string
	Config         string
	Init           InitOptions
}

type optionalBool struct {
	value *bool
	set   *bool
}

func (v optionalBool) String() string {
	if v.value == nil || !*v.value {
		return "false"
	}
	return "true"
}
func (v optionalBool) Set(value string) error {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	*v.value, *v.set = parsed, true
	return nil
}
func (optionalBool) IsBoolFlag() bool { return true }

type disableBool struct {
	value *bool
	set   *bool
}

func (v disableBool) String() string { return strconv.FormatBool(v.value != nil && !*v.value) }
func (v disableBool) Set(value string) error {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	*v.value, *v.set = !parsed, true
	return nil
}
func (disableBool) IsBoolFlag() bool { return true }

type stringList []string

func (v *stringList) String() string { return strings.Join(*v, ",") }
func (v *stringList) Set(value string) error {
	*v = append(*v, value)
	return nil
}

func Parse(args []string) (Command, error) {
	if len(args) == 0 {
		return Command{}, errors.New("a command is required")
	}
	c := Command{}
	remaining := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config", "--state-dir":
			if i+1 >= len(args) {
				return Command{}, fmt.Errorf("%s requires a value", args[i])
			}
			if args[i] == "--config" {
				c.ConfigPath = args[i+1]
			} else {
				c.StateDir = args[i+1]
			}
			i++
		case "--service":
			c.ServiceMode = true
		case "--share", "--endpoint", "--device-name", "--device-description", "--service-id", "--service-name", "--service-description", "--service-command", "--allow-tool":
			remaining = append(remaining, args[i])
			if i+1 < len(args) {
				remaining = append(remaining, args[i+1])
				i++
			}
		default:
			if strings.HasPrefix(args[i], "--config=") {
				c.ConfigPath = strings.TrimPrefix(args[i], "--config=")
			} else if strings.HasPrefix(args[i], "--state-dir=") {
				c.StateDir = strings.TrimPrefix(args[i], "--state-dir=")
			} else {
				remaining = append(remaining, args[i])
			}
		}
	}
	args = remaining
	if c.ServiceMode && len(args) == 0 {
		c.Name = "run"
		return c, nil
	}
	if len(args) == 0 {
		return Command{}, errors.New("a command is required")
	}
	c.Name = args[0]
	switch c.Name {
	case "init":
		if err := parseInit(args[1:], &c.Init); err != nil {
			return Command{}, err
		}
		return c, nil
	case "chmod":
		if len(args) != 3 || c.ServiceMode {
			return Command{}, errors.New("usage: minsh chmod +/-MODE MOUNT[/PATH]")
		}
		c.Mode, c.Target = args[1], args[2]
		return c, nil
	case "login":
		fs := flag.NewFlagSet("login", flag.ContinueOnError)
		fs.BoolVar(&c.NewDevice, "new-device", false, "start a new device enrollment")
		if err := fs.Parse(args[1:]); err != nil {
			return Command{}, err
		}
		if fs.NArg() != 0 {
			return Command{}, errors.New("login accepts no positional arguments")
		}
		return c, nil
	case "stdio":
		if len(args) != 1 {
			return Command{}, errors.New("stdio accepts only --config and --state-dir")
		}
		return c, nil
	case "start", "run":
		fs := flag.NewFlagSet(c.Name, flag.ContinueOnError)
		fs.BoolVar(&c.Detach, "detach", c.Detach, "run in the background")
		fs.BoolVar(&c.Detach, "d", c.Detach, "run in the background")
		if err := fs.Parse(args[1:]); err != nil {
			return Command{}, err
		}
		if fs.NArg() != 0 {
			return Command{}, fmt.Errorf("%s accepts no positional arguments", c.Name)
		}
		return c, nil
	case "service":
		if len(args) == 4 && args[1] == "install" && args[2] == "--account" {
			if runtime.GOOS != "windows" || strings.TrimSpace(args[3]) == "" {
				return Command{}, errors.New("--account requires a Windows service account")
			}
			c.ServiceAccount = args[3]
			args = args[:2]
		}
		if len(args) != 2 {
			return Command{}, errors.New("service requires install, uninstall, start, stop, restart, or status")
		}
		c.Service = args[1]
		switch c.Service {
		case "install", "uninstall", "start", "stop", "restart", "status":
			return c, nil
		default:
			return Command{}, fmt.Errorf("unknown service operation %q", c.Service)
		}
	case "config":
		if len(args) != 2 {
			return Command{}, errors.New("config requires validate or show")
		}
		c.Config = args[1]
		switch c.Config {
		case "validate", "show":
			return c, nil
		default:
			return Command{}, fmt.Errorf("unknown config operation %q", c.Config)
		}
	case "doctor":
		if len(args) == 2 && args[1] == "--providers" {
			c.CheckProviders = true
		} else if len(args) != 1 {
			return Command{}, errors.New("usage: minsh doctor [--providers]")
		}
		return c, nil
	case "status", "stop":
		if len(args) != 1 {
			return Command{}, fmt.Errorf("%s accepts no arguments", c.Name)
		}
		return c, nil
	default:
		return Command{}, fmt.Errorf("unknown command %q", c.Name)
	}
}

func parseInit(args []string, target *InitOptions) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.StringVar(&target.Share, "share", "", "publish a read-only directory using the embedded MINSH service")
	fs.StringVar(&target.Endpoint, "endpoint", "", "MINSH endpoint")
	fs.StringVar(&target.DeviceName, "device-name", "", "device name")
	fs.StringVar(&target.DeviceDescription, "device-description", "", "device description")
	fs.BoolVar(&target.NonInteractive, "non-interactive", false, "use defaults and provided flags without prompting")
	fs.BoolVar(&target.NonInteractive, "yes", false, "alias for --non-interactive")
	fs.BoolVar(&target.Force, "force", false, "replace an existing config")
	fs.BoolVar(&target.AddService, "add-service", false, "add a local stdio MCP service")
	fs.StringVar(&target.ServiceID, "service-id", "", "local MCP service ID")
	fs.StringVar(&target.ServiceName, "service-name", "", "local MCP service name")
	fs.StringVar(&target.ServiceDescription, "service-description", "", "local MCP service description")
	var supervisor optionalBool
	supervisor.value, supervisor.set = &target.Supervisor, &target.SupervisorSet
	fs.Var(supervisor, "supervisor", "enable the built-in supervisor")
	disableSupervisor := disableBool{value: &target.Supervisor, set: &target.SupervisorSet}
	fs.Var(disableSupervisor, "no-supervisor", "disable the built-in supervisor")
	var serviceCommand, allowTools stringList
	fs.Var(&allowTools, "allow-tool", "explicitly allow this MCP tool; repeat per tool")
	fs.Var(&serviceCommand, "service-command", "MCP service command argument; repeat for each argument")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("init accepts no positional arguments")
	}
	target.ServiceCommand = []string(serviceCommand)
	target.AllowTools = []string(allowTools)
	if len(allowTools) > 0 && !target.AddService {
		return errors.New("--allow-tool requires --add-service")
	}
	return nil
}

type Runner interface {
	Init(context.Context, InitOptions) error
	Login(context.Context, bool) error
	Status(context.Context) error
	Doctor(context.Context) error
	Config(context.Context, string) error
	Start(context.Context, bool) error
	Run(context.Context) error
	Stop(context.Context) error
	Service(context.Context, string) error
}

func Execute(ctx context.Context, args []string, runner Runner) error {
	if runner == nil {
		return errors.New("CLI runner is required")
	}
	c, err := Parse(args)
	if err != nil {
		return err
	}
	switch c.Name {
	case "init":
		return runner.Init(ctx, c.Init)
	case "chmod":
		editor, ok := runner.(interface {
			Chmod(context.Context, string, string) error
		})
		if !ok {
			return errors.New("local policy editing unavailable")
		}
		return editor.Chmod(ctx, c.Mode, c.Target)
	case "login":
		return runner.Login(ctx, c.NewDevice)
	case "status":
		return runner.Status(ctx)
	case "doctor":
		return runner.Doctor(ctx)
	case "config":
		return runner.Config(ctx, c.Config)
	case "start":
		return runner.Start(ctx, c.Detach)
	case "run":
		return runner.Run(ctx)
	case "stop":
		return runner.Stop(ctx)
	case "service":
		return runner.Service(ctx, c.Service)
	}
	return errors.New("unreachable command")
}
