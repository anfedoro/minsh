package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"minsh/client/internal/fssecure"
	"minsh/client/internal/model"
	"minsh/client/internal/paths"
)

const protocolVersion = 3

type ClientConfig = model.Config
type MuxConfig = model.MuxConfig
type DeviceConfig = model.DeviceConfig
type SupervisorConfig = model.SupervisorConfig
type ServiceConfig = model.ServiceConfig

type filePolicy struct {
	Default string `toml:"default"`
}
type fileConfig struct {
	Mounts                         []model.Mount        `toml:"mounts"`
	Policy                         filePolicy           `toml:"policy"`
	ProtocolVersion                *int                 `toml:"protocol_version"`
	MaxBundleMessages              *int                 `toml:"max_bundle_messages"`
	MaxBundleBytes                 *int                 `toml:"max_bundle_bytes"`
	MaxOutboundQueueDepth          *int                 `toml:"max_outbound_queue_depth"`
	MaxServiceQueueDepth           *int                 `toml:"max_service_queue_depth"`
	MaxConcurrentServiceOperations *int                 `toml:"max_concurrent_service_operations"`
	ServiceStartupTimeoutSeconds   *float64             `toml:"service_startup_timeout_seconds"`
	Mux                            fileMuxConfig        `toml:"server"`
	Device                         fileDeviceConfig     `toml:"device"`
	Supervisor                     fileSupervisorConfig `toml:"supervisor"`
	Services                       []fileServiceConfig  `toml:"services"`
}

type fileMuxConfig struct {
	Endpoint string `toml:"endpoint"`
}

type fileDeviceConfig struct {
	Name        string `toml:"name"`
	Description string `toml:"description"`
}

type fileSupervisorConfig struct {
	Enabled    bool              `toml:"enabled"`
	PolicyFile *string           `toml:"policy_file"`
	Profiles   map[string]string `toml:"profiles"`
}

type fileServiceConfig struct {
	ID          string            `toml:"id"`
	LocalID     string            `toml:"local_id"`
	Name        string            `toml:"name"`
	Description string            `toml:"description"`
	Command     []string          `toml:"command"`
	Env         map[string]string `toml:"env"`
}

func DefaultConfigPath() string {
	return paths.DefaultConfigPath()
}

// Write creates a validated config with private permissions. Existing files
// are preserved unless overwrite is explicitly true.
func Write(path string, value model.Config, overwrite bool) error {
	values := fileConfigFromModel(value, false)
	validated, err := build(values)
	if err != nil {
		return err
	}
	data, err := encode(fileConfigFromModel(validated, false))
	if err != nil {
		return err
	}
	if overwrite {
		return fssecure.WritePrivateFile(path, data)
	}
	return fssecure.WritePrivateFileExclusive(path, data)
}

// Validate applies the same value checks used when loading and writing TOML.
func Validate(value model.Config) error {
	_, err := build(fileConfigFromModel(value, false))
	return err
}

// Format returns the validated config as TOML. Service environment values are
// redacted when requested so config inspection does not print credentials.
func Format(value model.Config, redactEnvironment bool) (string, error) {
	values := fileConfigFromModel(value, redactEnvironment)
	if _, err := build(values); err != nil {
		return "", err
	}
	data, err := encode(values)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func fileConfigFromModel(value model.Config, redactEnvironment bool) fileConfig {
	protocol := value.ProtocolVersion
	if protocol == 0 {
		protocol = protocolVersion
	}
	maxMessages, maxBytes := value.MaxBundleMessages, value.MaxBundleBytes
	maxOutbound, maxService := value.MaxOutboundQueueDepth, value.MaxServiceQueueDepth
	maxConcurrent := value.MaxConcurrentServiceOperations
	timeout := value.ServiceStartupTimeoutSeconds
	result := fileConfig{
		Policy: filePolicy{Default: "deny"}, Mounts: append([]model.Mount(nil), value.Mounts...),
		ProtocolVersion: &protocol,
		Mux:             fileMuxConfig{Endpoint: value.Mux.Endpoint},
		Device:          fileDeviceConfig{Name: value.Device.Name, Description: value.Device.Description},
		Supervisor:      fileSupervisorConfig{Enabled: value.Supervisor.Enabled},
	}
	if redactEnvironment {
		for i, m := range result.Mounts {
			if len(m.Command) > 1 {
				result.Mounts[i].Command = []string{m.Command[0], "[REDACTED]"}
			}
		}
	}
	if len(value.Services) > 0 && maxMessages > 0 {
		result.MaxBundleMessages = &maxMessages
	}
	if len(value.Services) > 0 && maxBytes > 0 {
		result.MaxBundleBytes = &maxBytes
	}
	if len(value.Services) > 0 && maxOutbound > 0 {
		result.MaxOutboundQueueDepth = &maxOutbound
	}
	if len(value.Services) > 0 && maxService > 0 {
		result.MaxServiceQueueDepth = &maxService
	}
	if len(value.Services) > 0 && maxConcurrent > 0 {
		result.MaxConcurrentServiceOperations = &maxConcurrent
	}
	if timeout > 0 {
		result.ServiceStartupTimeoutSeconds = &timeout
	}
	if value.Supervisor.PolicyFile != "" && value.Supervisor.PolicyFile != "supervisor-policy.toml" {
		policy := value.Supervisor.PolicyFile
		result.Supervisor.PolicyFile = &policy
	}
	if len(value.Supervisor.PolicyProfiles) > 0 {
		result.Supervisor.Profiles = make(map[string]string, len(value.Supervisor.PolicyProfiles))
		for name, path := range value.Supervisor.PolicyProfiles {
			result.Supervisor.Profiles[name] = path
		}
	}
	for _, service := range value.Services {
		env := make(map[string]string, len(service.Env))
		for key, item := range service.Env {
			if redactEnvironment {
				item = "[REDACTED]"
			}
			env[key] = item
		}
		if redactEnvironment && len(service.Command) > 1 {
			service.Command = []string{service.Command[0], "[REDACTED]"}
		}
		result.Services = append(result.Services, fileServiceConfig{
			ID: service.LocalID, Name: service.Name, Description: service.Description,
			Command: append([]string(nil), service.Command...), Env: env,
		})
	}
	return result
}

func encode(value fileConfig) ([]byte, error) {
	var buffer bytes.Buffer
	if err := toml.NewEncoder(&buffer).Encode(value); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func Load(path string) (model.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return model.Config{}, err
	}
	return Decode(path, data)
}

// Decode validates the same configuration snapshot used for policy checks.
func Decode(path string, data []byte) (model.Config, error) {
	var values fileConfig
	meta, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&values)
	if err != nil {
		return model.Config{}, errors.New("cannot read or parse client TOML")
	}
	if len(meta.Undecoded()) > 0 {
		return model.Config{}, errors.New("unknown client configuration field")
	}
	if err := ValidateMounts(values.Mounts, path); err != nil {
		return model.Config{}, err
	}
	result, err := build(values)
	if err != nil {
		return model.Config{}, err
	}
	if result.Supervisor.PolicyFile, err = resolvePolicyPath(path, values.Supervisor.PolicyFile); err != nil {
		return model.Config{}, err
	}
	if len(values.Supervisor.Profiles) > 0 {
		result.Supervisor.PolicyProfiles = make(map[string]string, len(values.Supervisor.Profiles))
		for name, profilePath := range values.Supervisor.Profiles {
			resolved, resolveErr := resolvePolicyPath(path, &profilePath)
			if resolveErr != nil {
				return model.Config{}, resolveErr
			}
			result.Supervisor.PolicyProfiles[name] = resolved
		}
	}
	return result, nil
}

func LoadConfig(paths ...string) (model.Config, error) {
	switch len(paths) {
	case 0:
		return Load(DefaultConfigPath())
	case 1:
		return Load(paths[0])
	default:
		return model.Config{}, errors.New("LoadConfig accepts at most one path")
	}
}

func resolvePolicyPath(configPath string, policyPath *string) (string, error) {
	path := "supervisor-policy.toml"
	if policyPath != nil {
		path = *policyPath
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(configPath), path)
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve policy path: %w", err)
	}
	resolvedPath, err := filepath.EvalSymlinks(absolutePath)
	if err == nil {
		return resolvedPath, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("resolve policy path %q: %w", absolutePath, err)
	}
	resolvedDir, dirErr := filepath.EvalSymlinks(filepath.Dir(absolutePath))
	if dirErr == nil {
		return filepath.Join(resolvedDir, filepath.Base(absolutePath)), nil
	}
	if !errors.Is(dirErr, os.ErrNotExist) {
		return "", fmt.Errorf("resolve policy directory %q: %w", filepath.Dir(absolutePath), dirErr)
	}
	return absolutePath, nil
}

func build(v fileConfig) (model.Config, error) {
	result := model.Config{
		Services: []model.ServiceConfig{}, Supervisor: model.SupervisorConfig{PolicyFile: "supervisor-policy.toml"},
		ProtocolVersion: protocolVersion, MaxBundleMessages: 64, MaxBundleBytes: 1_048_576,
		MaxOutboundQueueDepth: 256, MaxServiceQueueDepth: 64,
		MaxConcurrentServiceOperations: 32, ServiceStartupTimeoutSeconds: 10,
	}
	if v.Policy.Default != "" && v.Policy.Default != "deny" {
		return model.Config{}, errors.New("policy.default must be deny")
	}
	if err := ValidateMounts(v.Mounts); err != nil {
		return model.Config{}, err
	}
	result.Mounts = v.Mounts
	if v.Mux.Endpoint != "" {
		result.Mux.Endpoint = v.Mux.Endpoint
		endpoint, err := canonicalEndpoint(result.Mux.Endpoint)
		if err != nil {
			return model.Config{}, err
		}
		result.Mux.Endpoint = endpoint
	}
	result.Device.Name, result.Device.Description = v.Device.Name, v.Device.Description
	if err := validateText("device.name", result.Device.Name, 1, 128); err != nil {
		return model.Config{}, err
	}
	if err := validateText("device.description", result.Device.Description, 0, 1024); err != nil {
		return model.Config{}, err
	}
	if result.Device.Name == "." || result.Device.Name == ".." || strings.ContainsAny(result.Device.Name, "/\\") {
		return model.Config{}, errors.New("invalid host name")
	}
	if v.Supervisor.Enabled {
		for _, m := range result.Mounts {
			if strings.EqualFold(m.Node(), "supervisor.mcp") {
				return model.Config{}, errors.New("reserved supervisor mount")
			}
		}
	}
	result.Supervisor.Enabled = v.Supervisor.Enabled
	if v.Supervisor.PolicyFile != nil {
		result.Supervisor.PolicyFile = *v.Supervisor.PolicyFile
	}
	if v.ProtocolVersion != nil && *v.ProtocolVersion != protocolVersion {
		return model.Config{}, fmt.Errorf("protocol_version must be %d", protocolVersion)
	}
	for _, item := range v.Services {
		id := item.ID
		if id == "" {
			id = item.LocalID
		}
		env := item.Env
		if env == nil {
			env = map[string]string{}
		}
		service := model.ServiceConfig{LocalID: id, Name: item.Name, Description: item.Description, Command: append([]string(nil), item.Command...), Env: env}
		if err := validateText("service id", service.LocalID, 1, 128); err != nil {
			return model.Config{}, err
		}
		if err := validateText("service name", service.Name, 1, 128); err != nil {
			return model.Config{}, err
		}
		if err := validateText("service description", service.Description, 0, 1024); err != nil {
			return model.Config{}, err
		}
		if len(service.Command) == 0 {
			return model.Config{}, errors.New("service command must not be empty")
		}
		for _, arg := range service.Command {
			if arg == "" {
				return model.Config{}, errors.New("service command arguments must not be empty")
			}
		}
		result.Services = append(result.Services, service)
	}
	limits := []struct {
		name  string
		value *int
		limit int
		set   func(int)
	}{
		{"max_bundle_messages", v.MaxBundleMessages, 1024, func(n int) { result.MaxBundleMessages = n }},
		{"max_bundle_bytes", v.MaxBundleBytes, 16_777_216, func(n int) { result.MaxBundleBytes = n }},
		{"max_outbound_queue_depth", v.MaxOutboundQueueDepth, 16_384, func(n int) { result.MaxOutboundQueueDepth = n }},
		{"max_service_queue_depth", v.MaxServiceQueueDepth, 4096, func(n int) { result.MaxServiceQueueDepth = n }},
		{"max_concurrent_service_operations", v.MaxConcurrentServiceOperations, 256, func(n int) { result.MaxConcurrentServiceOperations = n }},
	}
	for _, item := range limits {
		if item.value != nil {
			if *item.value <= 0 || *item.value > item.limit {
				return model.Config{}, fmt.Errorf("%s must be greater than 0 and at most %d", item.name, item.limit)
			}
			item.set(*item.value)
		}
	}
	if v.ServiceStartupTimeoutSeconds != nil {
		if *v.ServiceStartupTimeoutSeconds <= 0 {
			return model.Config{}, errors.New("service_startup_timeout_seconds must be greater than 0")
		}
		result.ServiceStartupTimeoutSeconds = *v.ServiceStartupTimeoutSeconds
	}
	return result, nil
}

func canonicalEndpoint(value string) (string, error) {
	if value == "" || value != strings.TrimSpace(value) {
		return "", errors.New("server.endpoint must be a canonical HTTP(S) URL")
	}
	if strings.ContainsAny(value, "?#") {
		return "", errors.New("server.endpoint must not contain a query or fragment")
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("server.endpoint must be an absolute root HTTP(S) URL without query, fragment, or credentials")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return "", errors.New("server.endpoint requires HTTPS outside loopback")
	}
	if u.Hostname() == "" {
		return "", errors.New("server.endpoint must contain a valid host")
	}
	if port := u.Port(); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 0 || n > 65535 {
			return "", errors.New("server.endpoint must contain a valid port")
		}
	}
	return strings.TrimSuffix(value, "/"), nil
}

func validateText(name, value string, min, max int) error {
	length := utf8.RuneCountInString(value)
	if length < min || length > max {
		return fmt.Errorf("%s length must be between %d and %d", name, min, max)
	}
	return nil
}

// PrivateSnapshot reads a user-only regular configuration file.
func PrivateSnapshot(name string) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !fssecure.PrivateFile(name, info) || info.Size() > 1<<20 || fssecure.RejectSymlinkPath(name) != nil {
		return nil, errors.New("expected a private, regular config file (private ACL or 0600, max 1 MiB)")
	}
	return os.ReadFile(name)
}

func LoadPrivate(name string) (model.Config, error) {
	raw, err := PrivateSnapshot(name)
	if err != nil {
		return model.Config{}, err
	}
	return Decode(name, raw)
}
