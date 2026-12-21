// Package onboarding creates the initial client configuration safely.
package onboarding

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"minsh/client/internal/config"
	"minsh/client/internal/fssecure"
	"minsh/client/internal/model"
)

const defaultEndpoint = "http://localhost:3600"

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

func Initialize(configPath, stateDir string, options InitOptions, input io.Reader, output io.Writer) error {
	if output == nil {
		output = io.Discard
	}
	if configPath == "" || stateDir == "" {
		return errors.New("config path and state directory are required")
	}
	if !options.NonInteractive && input == nil {
		return errors.New("console input is required for interactive initialization")
	}
	var reader *bufio.Reader
	if input != nil {
		reader = bufio.NewReader(input)
	}
	overwrite, err := confirmOverwrite(configPath, options, reader, output)
	if err != nil {
		return err
	}

	interactive := !options.NonInteractive
	endpoint := options.Endpoint
	if endpoint == "" && interactive {
		endpoint = defaultEndpoint
		value, err := ask(reader, output, "MINSH endpoint", endpoint)
		if err != nil {
			return err
		}
		endpoint = value
	}
	deviceName := options.DeviceName
	if deviceName == "" {
		deviceName = defaultDeviceName()
		if interactive {
			value, err := ask(reader, output, "Device name", deviceName)
			if err != nil {
				return err
			}
			deviceName = value
		}
	}
	description := options.DeviceDescription
	if description == "" {
		description = runtime.GOOS + " workstation"
		if interactive {
			value, err := ask(reader, output, "Device description", description)
			if err != nil {
				return err
			}
			description = value
		}
	}
	supervisorEnabled := options.Supervisor
	if !options.SupervisorSet && interactive {
		value, err := askYesNo(reader, output, "Enable built-in supervisor?", false)
		if err != nil {
			return err
		}
		supervisorEnabled = value
	}

	if interactive && options.Share == "" {
		options.Share, err = ask(reader, output, "Directory to share read-only (empty for none)", "")
		if err != nil {
			return err
		}
	}
	var mounts []model.Mount
	if options.Share != "" {
		path, err := filepath.Abs(options.Share)
		if err != nil {
			return err
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() || path == filepath.Dir(path) {
			return errors.New("--share requires an existing non-root directory")
		}
		exclude := []string{"**/.env", "**/.env.*", "**/*.key", "**/.git/**", "**/.ssh/**", "**/*.pem"}
		if home, err := os.UserHomeDir(); err == nil {
			if homeInfo, err := os.Stat(home); err == nil && os.SameFile(info, homeInfo) {
				exclude = append(exclude, homeExclusions(runtime.GOOS)...)
				if runtime.GOOS == "windows" {
					fmt.Fprintln(output, "Home directory selected. AppData and NTUSER.* are excluded. Review other personal files before granting chat access.")
				} else {
					fmt.Fprintln(output, "Home directory selected. Dotfiles and common private files are excluded. Review other personal files before granting chat access.")
				}
			}
		}
		mounts = append(mounts, model.Mount{Name: "workspace", Type: "filesystem", Path: path, Permissions: []string{"list", "read", "search", "pdf", "image"}, Exclude: exclude})
	}
	addService := options.AddService
	if !options.AddService && interactive {
		value, err := askYesNo(reader, output, "Add a local stdio MCP service now?", false)
		if err != nil {
			return err
		}
		addService = value
	}
	if addService {
		serviceID, serviceName, serviceDescription, command, err := collectService(reader, output, options, interactive)
		if err != nil {
			return err
		}
		allowed := options.AllowTools
		if interactive && len(allowed) == 0 {
			names, e := ask(reader, output, "Allowed tool names, comma-separated (empty for none)", "")
			if e != nil {
				return e
			}
			for _, n := range strings.Split(names, ",") {
				if n = strings.TrimSpace(n); n != "" {
					allowed = append(allowed, n)
				}
			}
		}
		if serviceDescription == "" {
			serviceDescription = serviceName
		}
		mounts = append(mounts, model.Mount{Name: serviceID, Type: "mcp", Description: serviceDescription, Command: command, AllowTools: allowed})
	}

	value := model.Config{Mounts: mounts,
		Mux:        model.MuxConfig{Endpoint: endpoint},
		Device:     model.DeviceConfig{Name: deviceName, Description: description},
		Supervisor: model.SupervisorConfig{Enabled: supervisorEnabled},
	}
	if err := config.ValidateMounts(mounts, configPath, stateDir); err != nil {
		return err
	}
	if err := config.Validate(value); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}
	if interactive {
		if err := reviewAccess(reader, output, value); err != nil {
			return err
		}
	}
	if err := fssecure.PreparePrivateDir(stateDir); err != nil {
		return fmt.Errorf("prepare state directory: %w", err)
	}
	if err := config.Write(configPath, value, overwrite); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	_, err = fmt.Fprintf(output, "Configuration created at %s\n", configPath)
	return err
}

func reviewAccess(reader *bufio.Reader, output io.Writer, value model.Config) error {
	var summary strings.Builder
	fmt.Fprintf(&summary, "\nReview host %q on %q\n", value.Device.Name, value.Mux.Endpoint)
	if len(value.Mounts) == 0 {
		summary.WriteString("No folders or external MCP services shared.\n")
	}
	for _, mount := range value.Mounts {
		switch mount.Type {
		case "filesystem":
			fmt.Fprintf(&summary, "Read-only folder %q -> %q\n  Permissions: %s\n  Exclusions: %s\n",
				mount.Name, mount.Path, strings.Join(mount.Permissions, ", "), strings.Join(mount.Exclude, ", "))
		case "mcp":
			// Arguments can contain credentials. Show only the service and its allowlist.
			fmt.Fprintf(&summary, "MCP service %q, allowed tools: %q\n", mount.Name, mount.AllowTools)
			summary.WriteString("  An external service can access data outside shared folders and may make changes.\n")
		}
	}
	fmt.Fprintf(&summary, "Built-in supervisor enabled: %t\n", value.Supervisor.Enabled)
	summary.WriteString("Every chat key granted access to this host receives these permissions.\n")
	if _, err := io.WriteString(output, summary.String()); err != nil {
		return err
	}
	confirmed, err := askYesNo(reader, output, "Save this configuration?", false)
	if err != nil {
		return err
	}
	if !confirmed {
		return errors.New("setup cancelled, configuration unchanged")
	}
	return nil
}

func homeExclusions(platform string) []string {
	patterns := []string{"**/.*", "Library", "**/credentials*", "**/secrets", "**/*.p12", "**/*.pfx", "**/*.db*", "**/*.sqlite*", "**/*backup*"}
	if platform == "windows" {
		patterns = append(patterns, "AppData", "NTUSER.*")
	}
	return patterns
}

func confirmOverwrite(configPath string, options InitOptions, reader *bufio.Reader, output io.Writer) (bool, error) {
	if !fileExists(configPath) || options.Force {
		return options.Force, nil
	}
	if options.NonInteractive {
		return false, fmt.Errorf("config already exists at %s; use --force to replace it", configPath)
	}
	if reader == nil {
		return false, errors.New("console input is required to confirm config overwrite")
	}
	confirmed, err := askYesNo(reader, output, "Config already exists. Replace it?", false)
	if err != nil {
		return false, err
	}
	if !confirmed {
		return false, errors.New("existing config was preserved")
	}
	return true, nil
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func ask(reader *bufio.Reader, output io.Writer, label, fallback string) (string, error) {
	if _, err := fmt.Fprintf(output, "%s [%s]: ", label, fallback); err != nil {
		return "", err
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(line)
	if value == "" {
		return fallback, nil
	}
	return value, nil
}

func askYesNo(reader *bufio.Reader, output io.Writer, label string, fallback bool) (bool, error) {
	defaultValue := "y/N"
	if fallback {
		defaultValue = "Y/n"
	}
	if _, err := fmt.Fprintf(output, "%s [%s] ", label, defaultValue); err != nil {
		return false, err
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer == "" {
		return fallback, nil
	}
	switch answer {
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return false, fmt.Errorf("answer yes or no to %q", label)
	}
}

func collectService(reader *bufio.Reader, output io.Writer, options InitOptions, interactive bool) (string, string, string, []string, error) {
	serviceID := options.ServiceID
	if serviceID == "" && interactive {
		value, err := ask(reader, output, "Service ID", "local-service")
		if err != nil {
			return "", "", "", nil, err
		}
		serviceID = value
	}
	serviceName := options.ServiceName
	if serviceName == "" {
		serviceName = serviceID
	}
	description := options.ServiceDescription
	if description == "" {
		description = "Local MCP service"
	}
	command := append([]string(nil), options.ServiceCommand...)
	if len(command) == 0 && interactive {
		value, err := ask(reader, output, "Command", "")
		if err != nil {
			return "", "", "", nil, err
		}
		command, err = splitCommand(value)
		if err != nil {
			return "", "", "", nil, err
		}
	}
	if serviceID == "" || len(command) == 0 {
		return "", "", "", nil, errors.New("adding a service requires --service-id and at least one --service-command argument")
	}
	return serviceID, serviceName, description, command, nil
}

func splitCommand(value string) ([]string, error) {
	var args []string
	var word strings.Builder
	quote := rune(0)
	escaped, started := false, false
	for _, r := range value {
		if escaped {
			word.WriteRune(r)
			escaped, started = false, true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			started = true
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			started = true
			continue
		}
		if r == ' ' || r == '\t' {
			if started {
				args = append(args, word.String())
				word.Reset()
				started = false
			}
			continue
		}
		word.WriteRune(r)
		started = true
	}
	if escaped || quote != 0 {
		return nil, errors.New("command has an unfinished escape or quote")
	}
	if started {
		args = append(args, word.String())
	}
	return args, nil
}

func defaultDeviceName() string {
	hostname, err := os.Hostname()
	if err != nil || strings.TrimSpace(hostname) == "" {
		return "my-device"
	}
	return strings.TrimSpace(hostname)
}
