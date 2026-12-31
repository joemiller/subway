package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

type config struct {
	Address       string        `yaml:"address"`
	ControlSocket string        `yaml:"control-socket"`
	ServerTTL     time.Duration `yaml:"server-ttl"`
	CallbackTTL   time.Duration `yaml:"callback-ttl"`
}

// loadConfig reads the file at path. If path is empty it reads the default
// location, where a missing file is not an error.
func loadConfig(path string) (config, error) {
	cfg := config{
		Address:     "~/.subway.sock",
		ServerTTL:   24 * time.Hour,
		CallbackTTL: time.Minute,
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return config{}, err
	}

	optional := path == ""
	if optional {
		path = filepath.Join(home, ".config", "subway", "config.yaml")
	}
	data, err := os.ReadFile(path)
	if err != nil && (!optional || !errors.Is(err, fs.ErrNotExist)) {
		return config{}, fmt.Errorf("read config: %w", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	// A file without any keys gives io.EOF.
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return config{}, fmt.Errorf("parse config %s: %w", path, err)
	}

	if cfg.Address == "" {
		return config{}, fmt.Errorf("config %s: address must not be empty", path)
	}
	if cfg.ServerTTL <= 0 || cfg.CallbackTTL <= 0 {
		return config{}, fmt.Errorf("config %s: server-ttl and callback-ttl must be positive", path)
	}
	cfg.Address = expandHome(cfg.Address, home)
	cfg.ControlSocket = expandHome(cfg.ControlSocket, home)
	return cfg, nil
}

func expandHome(path, home string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}
