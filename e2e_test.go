package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fakeCommand = `#!/bin/sh
echo "$*" >>"$HOME/${0##*/}.log"
if [ -e "$HOME/${0##*/}.fail" ]; then
  echo "fake failure" >&2
  exit 1
fi
`

// TestEndToEnd drives the real binary with the real client script. Only ssh and
// open are fake.
func TestEndToEnd(t *testing.T) {
	home := shortTempDir(t)
	fakeBin := filepath.Join(home, "bin")
	require.NoError(t, os.Mkdir(fakeBin, 0o700))
	for _, name := range []string{"ssh", "open"} {
		require.NoError(t, os.WriteFile(filepath.Join(fakeBin, name), []byte(fakeCommand), 0o700))
	}
	config := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte("control-socket: ~/cm\n"), 0o600))
	binary := filepath.Join(home, "subway")
	out, err := exec.Command("go", "build", "-ldflags", "-X main.version=v1.2.3", "-o", binary, ".").CombinedOutput()
	require.NoError(t, err, "%s", out)

	out, err = exec.Command(binary, "--version").CombinedOutput()
	require.NoError(t, err)
	assert.Equal(t, "subway v1.2.3\n", string(out))

	client := func(script, url string) (string, error) {
		cmd := exec.Command(filepath.Join("bin", script), url)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(home, name))
		require.NoError(t, err)
		return string(data)
	}

	out2, err := client("open", "https://example.com/")
	require.Error(t, err, "no daemon is running")
	assert.Contains(t, out2, "no reply from the subway daemon")

	var logs bytes.Buffer
	daemon := exec.Command(binary, "--config", config)
	daemon.Env = []string{"HOME=" + home, "PATH=" + fakeBin + ":/usr/bin:/bin"}
	daemon.Stderr = &logs
	require.NoError(t, daemon.Start())
	t.Cleanup(func() { _ = daemon.Process.Kill() })
	socket := filepath.Join(home, ".subway.sock")
	require.Eventually(t, func() bool {
		_, err := os.Stat(socket)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	port := freePort(t)
	url := fmt.Sprintf("https://example.com/?redirect_uri=http%%3A%%2F%%2Flocalhost%%3A%d&state=SECRET", port)
	spec := fmt.Sprintf("-L %d:localhost:%d none\n", port, port)
	control := "-F /dev/null -S " + filepath.Join(home, "cm") + " -O "

	for _, script := range []string{"open", "xdg-open"} {
		out, err := client(script, url)
		require.NoError(t, err, out)
		assert.Empty(t, out)
	}
	assert.Equal(t, url+"\n"+url+"\n", read("open.log"))
	assert.Equal(t, control+"forward "+spec+control+"forward "+spec, read("ssh.log"))

	out2, err = client("open", "file:///etc/passwd")
	require.Error(t, err)
	assert.Equal(t, "subway: error: only http and https URLs are accepted\n", out2)

	require.NoError(t, os.WriteFile(filepath.Join(home, "ssh.fail"), nil, 0o600))
	out2, err = client("open", fmt.Sprintf("http://localhost:%d/", freePort(t)))
	require.Error(t, err)
	assert.Contains(t, out2, "fake failure")
	assert.Equal(t, url+"\n"+url+"\n", read("open.log"), "failed requests never reach the browser")
	require.NoError(t, os.Remove(filepath.Join(home, "ssh.fail")))

	require.NoError(t, daemon.Process.Signal(syscall.SIGTERM))
	require.NoError(t, daemon.Wait())
	assert.Contains(t, read("ssh.log"), control+"cancel "+spec)
	assert.NoFileExists(t, socket)
	assert.NotContains(t, logs.String(), "SECRET")
}
