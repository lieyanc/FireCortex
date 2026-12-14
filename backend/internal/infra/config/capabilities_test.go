package config

import (
	"reflect"
	"testing"
)

func TestCapabilitiesServerModeEnablesCoreAndGatesAgentWorkspace(t *testing.T) {
	cfg := Config{}
	for name, enabled := range cfg.Capabilities().Flags() {
		want := name != "agentWorkspace"
		if enabled != want {
			t.Errorf("server mode default: %s = %v, want %v", name, enabled, want)
		}
	}

	// Only enabled flag without endpoint keeps agentWorkspace false.
	onlyFlag := Config{AgentRuntimeEnabled: true}
	if onlyFlag.Capabilities().AgentWorkspace {
		t.Fatal("agentWorkspace must remain false when sandboxd_endpoint is empty")
	}

	// Only endpoint without enabled flag keeps agentWorkspace false.
	onlyEndpoint := Config{AgentRuntimeSandboxdEndpoint: "unix:///run/sandboxd/sandboxd.sock"}
	if onlyEndpoint.Capabilities().AgentWorkspace {
		t.Fatal("agentWorkspace must remain false when agent_runtime.enabled is false")
	}

	// Both enabled and non-empty endpoint enable agentWorkspace.
	enabledCfg := Config{
		AgentRuntimeEnabled:          true,
		AgentRuntimeSandboxdEndpoint: "unix:///run/sandboxd/sandboxd.sock",
	}
	for name, enabled := range enabledCfg.Capabilities().Flags() {
		if !enabled {
			t.Errorf("server mode with agent runtime: %s should be enabled", name)
		}
	}
}

func TestCapabilitiesLocalModeKeepsOnlyMetering(t *testing.T) {
	cfg := Config{
		LocalMode:                    true,
		AgentRuntimeEnabled:          true,
		AgentRuntimeSandboxdEndpoint: "unix:///run/sandboxd/sandboxd.sock",
	}
	want := map[string]bool{
		"multiUser":         false,
		"registration":      false,
		"identityProviders": false,
		"accountSecurity":   false,
		"announcements":     false,
		"billingGating":     false,
		"usageMetering":     true,
		"contentModeration": false,
		"sharing":           false,
		"desktopDownload":   false,
		"agentWorkspace":    false,
	}
	if got := cfg.Capabilities().Flags(); !reflect.DeepEqual(got, want) {
		t.Fatalf("local mode capabilities = %v, want %v", got, want)
	}
}

// Enabled 的 switch 与 JSON 键名是两份清单；任一方增删而另一方没有跟上都在这里暴露。
func TestCapabilitiesEnabledMatchesEveryFlag(t *testing.T) {
	for _, cfg := range []Config{{}, {LocalMode: true}} {
		caps := cfg.Capabilities()
		flags := caps.Flags()
		if len(flags) == 0 {
			t.Fatal("no flags")
		}
		for name, enabled := range flags {
			if caps.Enabled(name) != enabled {
				t.Errorf("Enabled(%q) = %v, flag says %v", name, caps.Enabled(name), enabled)
			}
		}
	}
	// 每个键都必须能被 Enabled 区分：把它单独置真，其余为假。
	typ := reflect.TypeOf(Capabilities{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Tag.Get("json")
		var caps Capabilities
		reflect.ValueOf(&caps).Elem().Field(i).SetBool(true)
		if !caps.Enabled(name) {
			t.Errorf("Enabled(%q) does not read field %s", name, typ.Field(i).Name)
		}
	}
}

func TestCapabilitiesEnabledRejectsUnknownName(t *testing.T) {
	cfg := Config{}
	if cfg.Capabilities().Enabled("multiuser") {
		t.Fatal("unknown (miscased) name must not be enabled")
	}
}
