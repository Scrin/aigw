//go:build !embed

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/testutil"
)

// TestServeRefusesUIWithoutABuild: a binary built without -tags embed has no UI to serve, and says how to get one.
func TestServeRefusesUIWithoutABuild(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	file := filepath.Join(t.TempDir(), "aigw.yaml")
	_ = os.WriteFile(file, []byte(settingsConfig(fake, "ui: { enabled: true, auth: none }\n", "")), 0o600)
	err := runServer(context.Background(), file, config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}, io.Discard, hooks{})
	if err == nil || !strings.Contains(err.Error(), "-tags embed") {
		t.Errorf("serve: %v, want a refusal that says how to build the UI in", err)
	}
	if code := run([]string{"check-config", "--config", file}, nil, io.Discard, io.Discard); code != 1 {
		t.Errorf("check-config: %d, want 1", code)
	}
}
