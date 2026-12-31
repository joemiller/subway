package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoadConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	defaults := config{
		Address:     filepath.Join(home, ".subway.sock"),
		ServerTTL:   24 * time.Hour,
		CallbackTTL: time.Minute,
	}

	t.Run("missing default file", func(t *testing.T) {
		cfg, err := loadConfig("")
		require.NoError(t, err)
		assert.Equal(t, defaults, cfg)
	})
	t.Run("default file is read", func(t *testing.T) {
		dir := filepath.Join(home, ".config", "subway")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("address: /tmp/x.sock"), 0o600))
		defer func() { _ = os.Remove(path) }()
		cfg, err := loadConfig("")
		require.NoError(t, err)
		assert.Equal(t, "/tmp/x.sock", cfg.Address)
	})
	for name, content := range map[string]string{"empty file": "", "only comments": "# address: x\n"} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadConfig(writeConfig(t, content))
			require.NoError(t, err)
			assert.Equal(t, defaults, cfg)
		})
	}
	t.Run("all keys", func(t *testing.T) {
		cfg, err := loadConfig(writeConfig(t, `
address: ~/run/subway.sock
control-socket: ~/.ssh/cm/vm
server-ttl: 8h
callback-ttl: 90s
`))
		require.NoError(t, err)
		assert.Equal(t, config{
			Address:       filepath.Join(home, "run/subway.sock"),
			ControlSocket: filepath.Join(home, ".ssh/cm/vm"),
			ServerTTL:     8 * time.Hour,
			CallbackTTL:   90 * time.Second,
		}, cfg)
	})
}

func TestLoadConfigErrors(t *testing.T) {
	t.Run("explicit file is missing", func(t *testing.T) {
		_, err := loadConfig(filepath.Join(t.TempDir(), "none.yaml"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
	tests := map[string]string{
		"unknown key":      "network: unix",
		"invalid duration": "server-ttl: soon",
		"zero ttl":         "callback-ttl: 0s",
		"negative ttl":     "server-ttl: -1h",
		"empty address":    `address: ""`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig(writeConfig(t, content))
			assert.Error(t, err)
		})
	}
}
