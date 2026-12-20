package model

type Config struct {
	Mounts                         []Mount
	Mux                            MuxConfig
	Device                         DeviceConfig
	Services                       []ServiceConfig
	Supervisor                     SupervisorConfig
	ProtocolVersion                int
	MaxBundleMessages              int
	MaxBundleBytes                 int
	MaxOutboundQueueDepth          int
	MaxServiceQueueDepth           int
	MaxConcurrentServiceOperations int
	ServiceStartupTimeoutSeconds   float64
}

type MuxConfig struct {
	Endpoint string
}

type DeviceConfig struct {
	Name        string
	Description string
}

type SupervisorConfig struct {
	Enabled        bool
	PolicyFile     string
	PolicyProfiles map[string]string
}

type ServiceConfig struct {
	LocalID     string
	Name        string
	Description string
	Command     []string
	Env         map[string]string
}

// Mount is one explicitly granted subtree of the host namespace.
type Mount struct {
	Rules        map[string]string `toml:"rules,omitempty"`
	Name         string            `toml:"name"`
	Type         string            `toml:"type"`
	Path         string            `toml:"path,omitempty"`
	Description  string            `toml:"description,omitempty"`
	Instructions string            `toml:"instructions,omitempty"`
	Permissions  []string          `toml:"permissions,omitempty"`
	Exclude      []string          `toml:"exclude,omitempty"`
	Command      []string          `toml:"command,omitempty"`
	Discovery    string            `toml:"discovery,omitempty"`
	AllowTools   []string          `toml:"allow_tools,omitempty"`
	ToolModes    map[string]string `toml:"tool_modes,omitempty"`
}

func (m Mount) Node() string {
	if m.Type == "mcp" {
		return m.Name + ".mcp"
	}
	return m.Name
}
