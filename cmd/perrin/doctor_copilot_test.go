package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/config"
	"github.com/mevarx/Perrin/internal/provider"
)

// isolateConfigDir redirects all config paths to temp dir so tests never touch the real token.
func isolateConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("LOCALAPPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("HOME", dir)
	return dir
}

// A saved device-flow token must count; doctor once checked only env vars and disagreed with the provider.
func TestDoctorReportsCopilotTokenFromSavedFile(t *testing.T) {
	t.Setenv("PERRIN_TEST_COPILOT_TOKEN", "")
	isolateConfigDir(t)

	path := config.CopilotTokenPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("ghu_saved_by_device_flow"), 0o600); err != nil {
		t.Fatalf("failed to write saved token: %v", err)
	}

	p := provider.NewCopilotProvider(config.CopilotConfig{
		OAuthTokenEnv: "PERRIN_TEST_COPILOT_TOKEN",
		DefaultModel:  "gpt-4.1",
	})

	// Cancelled context fails the probe without dialling out; assertion is about token detection.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	line := copilotDoctorLine(p, ctx, "gpt-4.1")

	if strings.Contains(line, "no GitHub OAuth token") {
		t.Fatalf("doctor reported no token despite a saved device-flow token: %q", line)
	}
	if !strings.Contains(line, "copilot") {
		t.Errorf("doctor line should name the provider: %q", line)
	}
}

// With no token anywhere, doctor must still say so and point at the fix.
func TestDoctorReportsMissingCopilotToken(t *testing.T) {
	t.Setenv("PERRIN_TEST_COPILOT_TOKEN", "")
	isolateConfigDir(t)

	p := provider.NewCopilotProvider(config.CopilotConfig{OAuthTokenEnv: "PERRIN_TEST_COPILOT_TOKEN"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	line := copilotDoctorLine(p, ctx, "gpt-4.1")

	if !strings.Contains(line, "no GitHub OAuth token") {
		t.Errorf("doctor should report the missing token: %q", line)
	}
	if !strings.Contains(line, "perrin auth copilot") {
		t.Errorf("doctor should point at the login command: %q", line)
	}
	if !strings.Contains(line, "PERRIN_TEST_COPILOT_TOKEN") {
		t.Errorf("doctor should name the env var: %q", line)
	}
}
