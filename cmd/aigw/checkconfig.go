package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/telemetry"
	"github.com/Scrin/aigw/internal/webapi"
	"github.com/Scrin/aigw/internal/webui"
)

// checkConfig validates the config as serve would, secrets and telemetry included, and prints every effective setting
// and where its value came from.
func checkConfig(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stdout)
	path := fs.String("config", "", "the config file (default $AIGW_CONFIG, else "+config.DefaultPath+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	file := config.ResolvePath(*path, os.Getenv)
	cfg, raw, err := loadConfig(file)
	if err != nil {
		return err
	}
	env := config.OSEnv()
	tel, err := telemetry.Resolve(cfg, env)
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	if _, err := resolveSecrets(cfg, env); err != nil {
		return err
	}
	if cfg.UI.Enabled && webui.Files() == nil {
		return webapi.ErrNoUI
	}
	settings, err := effectiveSettings(cfg, raw, tel)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is valid.\n\n", file)
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SETTING\tVALUE\tSOURCE")
	for _, s := range settings {
		fmt.Fprintf(w, "%s\t%s\t%s\n", s.Key, s.Value, s.Source)
	}
	return w.Flush()
}

// effectiveSettings is every setting in effect and where it came from, as check-config prints it and the web UI shows
// it: the file's and the defaults, with the telemetry settings as the resolver worked them out, environment included.
func effectiveSettings(cfg *config.Config, raw []byte, tel *telemetry.Settings) ([]config.Setting, error) {
	settings, err := config.Effective(cfg, raw)
	if err != nil {
		return nil, err
	}
	out := make([]config.Setting, 0, len(settings)+len(tel.Lines))
	for _, s := range settings {
		if !strings.HasPrefix(s.Key, "telemetry.") {
			out = append(out, s) // the telemetry resolver knows the env's part
		}
	}
	for _, l := range tel.Lines {
		out = append(out, config.Setting{Key: l.Key, Value: l.Value, Source: l.Source})
	}
	return out, nil
}

// loadConfig reads and validates the config file, returning the file as read too.
func loadConfig(path string) (*config.Config, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the config file: %w", err)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, raw, nil
}
