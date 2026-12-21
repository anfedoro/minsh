// Package doctor performs local and remote readiness checks without exposing secrets.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"time"

	"minsh/client/internal/config"
	"minsh/client/internal/credentials"
	"minsh/client/internal/identity"
	"minsh/client/internal/model"
	"minsh/client/internal/paths"
	"minsh/client/internal/service"
	"minsh/client/internal/tunnel"
	"minsh/client/internal/version"
	"minsh/client/stdio/shell"
)

type result struct {
	name   string
	detail string
	status string
	fatal  bool
}

var inspectService = service.Inspect

func verifyTunnelAuth(ctx context.Context, creds *credentials.CredentialRecord) error {
	dialer := tunnel.NewWebSocketDialer(creds.MuxEndpoint, creds.TunnelID, creds.AccessToken)
	conn, err := dialer.Dial(ctx)
	if err != nil {
		return tunnel.ClassifyDialError(err)
	}
	return conn.Close()
}

func Run(ctx context.Context, p paths.Paths, executable string, output io.Writer, checkProviders bool) error {
	if output == nil {
		output = io.Discard
	}
	var checks []result
	add := func(name string, err error, detail string, fatal bool) {
		item := result{name: name, detail: detail, fatal: fatal}
		if err == nil {
			item.status = "✓"
		} else if fatal {
			item.status = "✗"
			item.detail = err.Error()
		} else {
			item.status = "!"
			item.detail = err.Error()
		}
		checks = append(checks, item)
	}

	add("binary version", nil, version.Identity(), false)

	configInfo, configErr := os.Lstat(p.ConfigPath)
	var cfgLoaded bool
	var cfgPathConfig config.ClientConfig
	if configErr == nil && configInfo.Mode().IsRegular() && configInfo.Mode()&os.ModeSymlink == 0 {
		cfgPathConfig, configErr = config.LoadPrivate(p.ConfigPath)
		if configErr == nil {
			cfgLoaded = true
			add("config exists / parses", nil, p.ConfigPath, true)
		} else {
			add("config exists / parses", configErr, "", true)
		}
	} else if configErr == nil {
		add("config exists / parses", errors.New("config is not a regular file"), "", true)
	} else {
		add("config exists / parses", configErr, "", true)
	}
	if configErr == nil {
		if runtime.GOOS == "windows" {
			add("config permissions", nil, "private Windows ACL", true)
		} else if configInfo.Mode().Perm()&0077 == 0 && configInfo.Mode().Perm()&0400 != 0 {
			add("config permissions", nil, fmt.Sprintf("mode %04o", configInfo.Mode().Perm()), true)
		} else {
			add("config permissions", fmt.Errorf("mode %04o grants group or other access", configInfo.Mode().Perm()), "", true)
		}
	} else {
		add("config permissions", errors.New("cannot check permissions without a readable config"), "", true)
	}

	stateInfo, stateErr := os.Lstat(p.StateDir)
	stateReady := false
	if stateErr == nil && stateInfo.IsDir() {
		if runtime.GOOS == "windows" {
			add("state directory", errors.New("Windows ACL privacy is not inspected by this build"), p.StateDir, false)
			stateReady = true
		} else if stateInfo.Mode().Perm() == 0700 {
			add("state directory", nil, p.StateDir, true)
			stateReady = true
		} else {
			add("state directory", fmt.Errorf("expected mode 0700, got %04o", stateInfo.Mode().Perm()), p.StateDir, true)
		}
	} else if stateErr == nil {
		add("state directory", errors.New("state path is not a directory"), p.StateDir, true)
	} else {
		add("state directory", stateErr, p.StateDir, true)
	}

	if !cfgLoaded || !stateReady {
		add("authentication usable", errors.New("skipped because config or state is unavailable or not private"), "", true)
	} else if cfgPathConfig.Mux.Endpoint == "" {
		add("local stdio", nil, "no server configured", false)
	} else {
		creds, credentialErr := credentials.NewCredentialStore(p.CredentialsPath).Read()
		if credentialErr == nil && creds != nil {
			credentialErr = creds.Validate()
			if credentialErr == nil && creds.MuxEndpoint != cfgPathConfig.Mux.Endpoint {
				credentialErr = errors.New("credentials belong to another MINSH endpoint")
			}
			if credentialErr == nil {
				add("credentials", nil, "present and valid", true)
			} else {
				add("credentials", credentialErr, "", true)
			}
		} else if credentialErr == nil {
			add("credentials", errors.New("credentials are missing; run login"), "", true)
		} else {
			add("credentials", credentialErr, "", true)
		}

		var active *identity.Record
		var identityErr error
		if active, identityErr = identity.NewStore(p.IdentityPath).Read(); identityErr == nil && active == nil {
			identityErr = errors.New("device identity is missing; run login")
		}
		if identityErr == nil && active != nil {
			if active.ConnectorID == nil {
				identityErr = errors.New("device identity is not enrolled; run login")
			} else if active.MuxEndpoint != cfgPathConfig.Mux.Endpoint {
				identityErr = errors.New("device identity belongs to another MINSH endpoint")
			}
			if creds != nil && active.ConnectorID != nil && (*active.ConnectorID != creds.ConnectorID || active.RealmID != nil && creds.RealmID != nil && *active.RealmID != *creds.RealmID) {
				identityErr = errors.New("device identity and credentials are inconsistent")
			}
		}
		add("device identity", identityErr, "present and consistent", true)

		endpointCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		status, err := probeEndpoint(endpointCtx, cfgPathConfig.Mux.Endpoint)
		cancel()
		if err == nil && status != http.StatusUnauthorized {
			err = fmt.Errorf("expected MINSH authentication challenge, received HTTP %d", status)
		}
		add("MINSH endpoint reachable", err, fmt.Sprintf("HTTP %d", status), true)

		if creds == nil || credentialErr != nil || identityErr != nil {
			add("authentication usable", errors.New("skipped because credentials or device identity are unavailable"), "", true)
		} else if err != nil {
			add("authentication usable", errors.New("skipped because the MINSH endpoint check failed"), "", true)
		} else {
			authCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			err := verifyTunnelAuth(authCtx, creds)
			cancel()
			if err == nil {
				add("authentication usable", nil, "MINSH accepted the tunnel credentials", true)
			} else {
				add("authentication usable", err, "", true)
			}
		}

	}
	if cfgLoaded {
		policyErr := shell.ValidateConfig(cfgPathConfig, p)
		add("mount policy", policyErr, "valid", true)
		for _, m := range cfgPathConfig.Mounts {
			if m.Type != "mcp" {
				continue
			}
			name := "mount " + m.Node()
			if err := config.ValidatePrograms([]model.Mount{m}); err != nil {
				add(name, errors.New("MCP program unavailable"), "", true)
			} else if m.Discovery != "auto" && len(m.AllowTools) == 0 {
				add(name, nil, "no tools allowed, provider not started", false)
			} else if !checkProviders {
				add(name, nil, "executable present, use doctor --providers to check the catalog", false)
			} else if policyErr != nil || !stateReady {
				add(name, errors.New("catalog check skipped due to invalid policy or state"), "", true)
			} else {
				count, err := shell.CheckProvider(ctx, m)
				detail := fmt.Sprintf("catalog verified, %d allowed tool(s)", count)
				if m.Discovery == "auto" {
					detail = fmt.Sprintf("catalog verified, %d discovered tool(s), review trust and permissions in the console", count)
				}
				add(name, err, detail, true)
			}
		}
	}

	serviceCfg := service.Config{Executable: executable, ConfigPath: p.ConfigPath, StateDir: p.StateDir}
	var serviceState service.State
	serviceErr := service.CheckUserSession(ctx)
	if serviceErr == nil {
		if runtime.GOOS == "linux" {
			add("systemd user session", nil, "reachable", false)
		}
		serviceState, serviceErr = inspectService(ctx, serviceCfg)
	}
	if serviceErr != nil {
		add("background service", serviceErr, "", false)
	} else if !serviceState.Installed {
		add("background service", nil, "not installed (optional)", false)
	} else if serviceState.Running {
		add("background service", nil, "installed and running", false)
	} else {
		add("background service", errors.New("installed but not running"), serviceState.Detail, false)
	}

	failed := false
	for _, item := range checks {
		if _, err := fmt.Fprintf(output, "%s %s", item.status, item.name); err != nil {
			return err
		}
		if item.detail != "" {
			if _, err := fmt.Fprintf(output, ": %s", item.detail); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(output); err != nil {
			return err
		}
		failed = failed || item.status == "✗" && item.fatal
	}
	if failed {
		return errors.New("doctor found one or more issues")
	}
	return nil
}

func probeEndpoint(ctx context.Context, endpoint string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode, nil
}
