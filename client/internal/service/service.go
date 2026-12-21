// Package service manages a per-user background service for the client.
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"minsh/client/internal/fssecure"
)

const (
	// CredentialsRejectedExitCode tells systemd to wait for operator action.
	CredentialsRejectedExitCode = 77
	Name                        = "minsh"
	UnitName                    = Name + ".service"
	LaunchLabel                 = "org.minsh.client"
	managedTag                  = "Managed by minsh."
)

type Config struct {
	Account    string
	Executable string
	ConfigPath string
	StateDir   string
}

type State struct {
	PID       int
	Installed bool
	Loaded    bool
	Running   bool
	Detail    string
}

func validate(c Config) error {
	if c.Executable == "" || c.ConfigPath == "" || c.StateDir == "" {
		return errors.New("service executable, config path, and state directory are required")
	}
	for _, value := range []string{c.Executable, c.ConfigPath, c.StateDir} {
		if strings.ContainsRune(value, '\x00') || strings.ContainsAny(value, "\r\n") {
			return errors.New("service paths must not contain control characters")
		}
	}
	return nil
}

func serviceArgs(c Config) []string {
	return []string{c.Executable, "--config", c.ConfigPath, "--state-dir", c.StateDir, "run"}
}

func writeManaged(path, contents string) error {
	dir := filepath.Dir(path)
	if err := fssecure.RejectSymlinkPath(dir); err != nil {
		return fmt.Errorf("service directory is unsafe: %w", err)
	}
	// This directory can contain other applications' service definitions.
	// Create it privately when absent, but preserve existing permissions.
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("prepare service directory: %w", err)
	}
	parent, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" && parent.Mode().Perm()&0022 != 0 {
		return errors.New("service directory is writable by group or others")
	}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to replace non-regular service definition %q", path)
		}
		old, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(old), managedTag) {
			return fmt.Errorf("refusing to replace unmanaged service definition %q", path)
		}
		if string(old) == contents {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := fssecure.CreatePrivateTemp(dir, "."+filepath.Base(path)+".")
	if err != nil {
		return fmt.Errorf("create service definition: %w", err)
	}
	if _, err := f.WriteString(contents); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return fmt.Errorf("write service definition: %w", err)
	}
	if err := fssecure.FinalizePrivateTemp(f, path); err != nil {
		return fmt.Errorf("write service definition: %w", err)
	}
	return nil
}

func isManaged(path string) (bool, error) {
	if err := fssecure.RejectSymlinkPath(filepath.Dir(path)); err != nil {
		return false, fmt.Errorf("service directory is unsafe: %w", err)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("refusing to modify non-regular service definition %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if !strings.Contains(string(data), managedTag) {
		return false, fmt.Errorf("refusing to modify unmanaged service definition %q", path)
	}
	return true, nil
}

func removeManaged(path string) error {
	managed, err := isManaged(path)
	if err != nil || !managed {
		return err
	}
	return os.Remove(path)
}

// SystemdUnit returns a user service definition suitable for ~/.config/systemd/user.
func SystemdUnit(c Config) (string, error) {
	if err := validate(c); err != nil {
		return "", err
	}
	// The user manager launches the unit from a different working directory.
	for _, path := range []*string{&c.Executable, &c.ConfigPath, &c.StateDir} {
		absolute, err := filepath.Abs(*path)
		if err != nil {
			return "", fmt.Errorf("resolve service path: %w", err)
		}
		*path = absolute
	}
	args := serviceArgs(c)
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = quoteSystemdArg(arg)
	}
	return "# " + managedTag + "\n" +
		"[Unit]\n" +
		"Description=MINSH Client\n" +
		"After=network-online.target\n" +
		"Wants=network-online.target\n\n" +
		"[Service]\n" +
		"Type=simple\n" +
		"ExecStart=" + strings.Join(quoted, " ") + "\n" +
		"Restart=on-failure\n" +
		"RestartPreventExitStatus=" + strconv.Itoa(CredentialsRejectedExitCode) + "\n" +
		"RestartSec=5s\n" +
		"StandardOutput=journal\n" +
		"StandardError=journal\n\n" +
		"[Install]\n" +
		"WantedBy=default.target\n", nil
}

func quoteSystemdArg(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			out.WriteString(`\\`)
		case '"':
			out.WriteString(`\"`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '%':
			out.WriteString("%%")
		case '$':
			out.WriteString("$$")
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&out, `\x%02x`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

// LaunchdPlist returns a per-user LaunchAgent property list.
func LaunchdPlist(c Config) (string, error) {
	if err := validate(c); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!-- " + managedTag + " -->\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\"><dict>\n")
	b.WriteString("<key>Label</key><string>" + xmlEscape(LaunchLabel) + "</string>\n")
	b.WriteString("<key>ProgramArguments</key><array>\n")
	for _, arg := range serviceArgs(c) {
		b.WriteString("<string>" + xmlEscape(arg) + "</string>\n")
	}
	b.WriteString("</array>\n")
	b.WriteString("<key>RunAtLoad</key><true/>\n")
	b.WriteString("<key>KeepAlive</key><true/>\n")
	b.WriteString("<key>StandardOutPath</key><string>" + xmlEscape(filepath.Join(c.StateDir, "client.stdout.log")) + "</string>\n")
	b.WriteString("<key>StandardErrorPath</key><string>" + xmlEscape(filepath.Join(c.StateDir, "client.stderr.log")) + "</string>\n")
	b.WriteString("</dict></plist>\n")
	return b.String(), nil
}

func xmlEscape(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	value = strings.ReplaceAll(value, `"`, "&quot;")
	return strings.ReplaceAll(value, "'", "&apos;")
}

func Install(ctx context.Context, c Config) error          { return install(ctx, c) }
func Uninstall(ctx context.Context, c Config) error        { return uninstall(ctx, c) }
func Start(ctx context.Context, c Config) error            { return start(ctx, c) }
func Stop(ctx context.Context, c Config) error             { return stop(ctx, c) }
func Restart(ctx context.Context, c Config) error          { return restart(ctx, c) }
func Inspect(ctx context.Context, c Config) (State, error) { return inspect(ctx, c) }

func parseLaunchctlPrint(output string) State {
	state := State{Installed: true, Loaded: true, Detail: "loaded"}
	// launchctl also prints state and pid inside nested records. Only the
	// first level of indented fields describes the LaunchAgent itself.
	jobIndent := 0
	for line := range strings.SplitSeq(output, "\n") {
		field := strings.TrimLeft(line, " \t")
		indent := len(line) - len(field)
		key, value, ok := strings.Cut(field, " = ")
		if !ok || indent == 0 {
			continue
		}
		if jobIndent == 0 {
			jobIndent = indent
		}
		if indent != jobIndent {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "pid":
			state.PID, _ = strconv.Atoi(value)
		case "state":
			state.Running = value == "running"
		}
	}
	return state
}
