// Package paths defines the client persistence locations.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

const applicationName = "minsh"

// Paths contains persistence paths. StateDirOverride affects only state files;
// configuration remains in the platform configuration directory.
type Paths struct {
	ConfigPath          string
	StateDir            string
	CredentialsPath     string
	IdentityPath        string
	PIDPath             string
	LogPath             string
	StartupLockPath     string
	ShutdownRequestPath string
}

// New returns platform-compatible paths. A non-empty stateDirOverride is an
// explicit override for the state root and is not interpreted as a config root.
func New(stateDirOverride string) Paths {
	stateDir := defaultStateDir()
	if stateDirOverride != "" {
		stateDir = stateDirOverride
	}
	return Paths{
		ConfigPath:          filepath.Join(defaultConfigDir(), applicationName, "config.toml"),
		StateDir:            stateDir,
		CredentialsPath:     filepath.Join(stateDir, "credentials.json"),
		IdentityPath:        filepath.Join(stateDir, "device_identity.json"),
		PIDPath:             filepath.Join(stateDir, "client.pid"),
		LogPath:             filepath.Join(stateDir, "client.stderr.log"),
		StartupLockPath:     filepath.Join(stateDir, "client.pid.starting"),
		ShutdownRequestPath: filepath.Join(stateDir, "client.shutdown"),
	}
}

// Default returns paths using platform defaults.
func Default() Paths { return New("") }

// DefaultConfigPath returns the Python-compatible default config file path.
func DefaultConfigPath() string { return Default().ConfigPath }

// DefaultStateDir returns the Python-compatible default state directory.
func DefaultStateDir() string { return Default().StateDir }

func defaultConfigDir() string {
	userConfig, _ := os.UserConfigDir()
	return platformConfigDir(runtime.GOOS, os.Getenv("LOCALAPPDATA"), userConfig, userHome())
}

func platformConfigDir(goos, localAppData, userConfig, home string) string {
	switch goos {
	case "windows":
		if localAppData != "" {
			return localAppData
		}
	case "darwin":
		return filepath.Join(home, "Library", "Application Support")
	default:
		if userConfig != "" {
			return userConfig
		}
	}
	return filepath.Join(home, ".config")
}

func defaultStateDir() string {
	return platformStateDir(runtime.GOOS, os.Getenv("XDG_STATE_HOME"), os.Getenv("LOCALAPPDATA"), userHome())
}

func platformStateDir(goos, xdgStateHome, localAppData, home string) string {
	switch goos {
	case "windows":
		if localAppData != "" {
			return filepath.Join(localAppData, applicationName)
		}
		return filepath.Join(home, applicationName)
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", applicationName)
	default:
		if xdgStateHome != "" {
			return filepath.Join(xdgStateHome, applicationName)
		}
		return filepath.Join(home, ".local", "state", applicationName)
	}
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return home
}
