package cli

import (
	"runtime"
	"strings"
	"testing"
)

func TestClientPlatformServiceAccountArgument(t *testing.T) {
	cmd, err := Parse([]string{"service", "install", "--account", "DOMAIN\\reader$"})
	if runtime.GOOS == "windows" {
		if err != nil || cmd.ServiceAccount != "DOMAIN\\reader$" || cmd.Service != "install" {
			t.Fatal(cmd, err)
		}
	} else if err == nil {
		t.Fatal("accepted a Windows account on another platform")
	}
	for _, op := range []string{"status", "start", "restart", "stop", "uninstall"} {
		if _, err := Parse([]string{"service", op, "--account", "DOMAIN\\reader$"}); err == nil {
			t.Errorf("unexpected account argument for %s", op)
		}
	}
}

func TestParseCommandsAndGlobalOptions(t *testing.T) {
	tests := []struct {
		args              []string
		name              string
		detach, newDevice bool
	}{
		{[]string{"--config", "client.toml", "--state-dir=/tmp/state", "start", "-d"}, "start", true, false},
		{[]string{"--config=client.toml", "--state-dir", "/tmp/state", "run", "--detach"}, "run", true, false},
		{[]string{"login", "--new-device", "--state-dir", "/tmp/state"}, "login", false, true},
		{[]string{"service", "status"}, "service", false, false},
	}
	for _, tt := range tests {
		got, err := Parse(tt.args)
		if err != nil {
			t.Fatalf("Parse(%v): %v", tt.args, err)
		}
		if got.Name != tt.name || got.Detach != tt.detach || got.NewDevice != tt.newDevice {
			t.Fatalf("Parse(%v) = %#v", tt.args, got)
		}
	}
}

func TestParseRejectsUnknownCommand(t *testing.T) {
	if _, err := Parse([]string{"bogus"}); err == nil {
		t.Fatal("expected unknown command error")
	}
}

func TestParseDeploymentCommands(t *testing.T) {
	for _, operation := range []string{"install", "start", "stop", "restart", "status", "uninstall"} {
		got, err := Parse([]string{"service", operation})
		if err != nil || got.Service != operation {
			t.Fatalf("Parse(service %s) = %#v, %v", operation, got, err)
		}
	}
	for _, operation := range []string{"validate", "show"} {
		got, err := Parse([]string{"config", operation})
		if err != nil || got.Config != operation {
			t.Fatalf("Parse(config %s) = %#v, %v", operation, got, err)
		}
	}
	for _, command := range []string{"status", "doctor"} {
		got, err := Parse([]string{command})
		if err != nil || got.Name != command {
			t.Fatalf("Parse(%s) = %#v, %v", command, got, err)
		}
	}
}

func TestParseInitOptions(t *testing.T) {
	got, err := Parse([]string{
		"--config", "custom.toml", "--state-dir", "/tmp/client", "init",
		"--endpoint", "https://mux.example.test", "--device-name", "laptop",
		"--device-description", "workstation", "--no-supervisor", "--add-service",
		"--allow-tool", "one", "--allow-tool", "two", "--service-id", "echo", "--service-command", "/usr/bin/echo", "--service-command", "ready", "--service-command", "--config",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "init" || got.ConfigPath != "custom.toml" || got.StateDir != "/tmp/client" || got.Init.Endpoint != "https://mux.example.test" || got.Init.DeviceName != "laptop" || got.Init.DeviceDescription != "workstation" || got.Init.Supervisor || !got.Init.SupervisorSet || !got.Init.AddService {
		t.Fatalf("init command = %#v", got)
	}
	if strings.Join(got.Init.AllowTools, ",") != "one,two" {
		t.Fatal("missing tool grants")
	}
	if strings.Join(got.Init.ServiceCommand, "\x00") != "/usr/bin/echo\x00ready\x00--config" {
		t.Fatalf("service command = %#v", got.Init.ServiceCommand)
	}
}

func TestParseInitRejectsIncompleteFlags(t *testing.T) {
	if _, err := Parse([]string{"init", "unexpected"}); err == nil {
		t.Fatal("unexpected positional init argument was accepted")
	}
}

func TestProviderCheckIsExplicit(t *testing.T) {
	for _, args := range [][]string{{"doctor"}, {"doctor", "--providers"}} {
		c, err := Parse(args)
		if err != nil || c.CheckProviders != (len(args) == 2) {
			t.Fatalf("%v: %+v %v", args, c, err)
		}
	}
	for _, args := range [][]string{{"status", "--providers"}, {"doctor", "--provider"}, {"doctor", "--providers", "extra"}} {
		if _, err := Parse(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
