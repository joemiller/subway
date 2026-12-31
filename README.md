# subway

Open URLs from a remote SSH host in the browser on your Mac.

```
 remote host                          Mac
┌───────────────────────┐            ┌───────────────────────────────┐
│ open URL              │            │ subway daemon ──► browser     │
│   │                   │    SSH     │   ▲      │                    │
│   ▼                   │ connection │   │      ▼                    │
│ ~/.subway.sock ───────┼────────────┼───┘    ssh -O forward         │
│                       │            │          (localhost ports)    │
└───────────────────────┘            └───────────────────────────────┘
```

The daemon runs on the Mac and listens on a unix socket. SSH forwards that
socket to the remote host, where a fake `open` or `xdg-open` sends URLs to it.

Some URLs need a port on the remote host, such as a development server on
`http://localhost:3000` or a login page that redirects to
`http://localhost:38947`. The daemon forwards that port through your existing SSH
connection before it opens the browser. If the connection is replaced, the
forwards come back within about 10 seconds.

## Setup

### Mac

Coming from `superbrothers/opener`? Read [Migration](#migration) first.

```sh
brew install joemiller/taps/subway
brew services start joemiller/taps/subway
```

The log is in `$(brew --prefix)/var/log/subway.log`. It never contains the path
or query string of a URL.

Forward the socket in `~/.ssh/config`. Port forwarding also needs a
ControlMaster with a fixed socket path:

```
Host my-vm
  RemoteForward /home/<remote user>/.subway.sock /Users/<mac user>/.subway.sock
  ControlMaster auto
  ControlPath ~/.ssh/my-vm.sock
  ControlPersist 60m
```

Then set the same path in `~/.config/subway/config.yaml` and restart the service:

```yaml
control-socket: ~/.ssh/my-vm.sock
```

### Remote host

Install the client. It needs `bash` and the OpenBSD version of `nc`
(`netcat-openbsd` on Debian and Ubuntu).

```sh
mkdir -p ~/bin
curl -fLo ~/bin/xdg-open https://raw.githubusercontent.com/joemiller/subway/main/bin/xdg-open
chmod 755 ~/bin/xdg-open
ln -s xdg-open ~/bin/open
```

Put `~/bin` first in your `PATH`.

By default, sshd does not replace the socket of an earlier connection. Create
`/etc/ssh/sshd_config.d/subway.conf` with this line, then restart sshd:

```
StreamLocalBindUnlink yes
```

Reconnect, then test it:

```sh
open https://example.com/
```

The client exits with an error if the URL was not opened.

## Configuration

The daemon reads `~/.config/subway/config.yaml`, or the file given with
`--config`. All keys are optional. An unknown key is an error.

| Key | Default | Meaning |
| --- | --- | --- |
| `address` | `~/.subway.sock` | Unix socket to listen on. |
| `control-socket` | none | SSH ControlMaster socket. Port forwarding is off without it. SSH tokens such as `%h` do not work here. |
| `server-ttl` | `24h` | How long to keep a port that a URL points at directly. |
| `callback-ttl` | `1m` | How long to keep a port found in a query parameter, such as `redirect_uri`. |

Opening a URL again restarts the time for its port.

## Port forwarding details

- Ports 80 and 443 are never forwarded.
- If something else already listens on the port, such as a `LocalForward` from
  your SSH config, subway logs a warning, opens the URL and leaves the port alone.
- If the forward fails, the browser does not open and the client prints the reason.
- subway removes its forwards when it stops.
- If you add a `LocalForward` with the target `localhost:<port>` for a port that
  subway already manages, subway can remove it when the time is up.
- After a crash or `kill -9`, the old forwards stay in the ControlMaster and the
  new daemon leaves them alone. Run `ssh -O exit my-vm` and reconnect.

## Migration

subway replaces `superbrothers/opener`. It uses its own socket and config, so
both can run at the same time while you switch.

1. Install subway and write its config as shown in [Setup](#mac). These keys
   changed from `~/.config/opener/config.yaml`:

   | Old key | New key |
   | --- | --- |
   | `network: unix` | Remove it. |
   | `network: tcp` | Not supported. Only unix sockets work. |
   | `address` | Remove it, so that subway uses its own socket. |
   | `auto-forward-control-socket` | `control-socket` |
   | `auto-forward-ttl` | `callback-ttl`, and `server-ttl` for direct localhost URLs |

2. Add the `RemoteForward` for `~/.subway.sock` to `~/.ssh/config`. Then close
   the ControlMaster and reconnect:

   ```sh
   ssh -O exit my-vm
   ssh my-vm
   ```

3. Replace the client scripts on the remote host, and test them with
   `open https://example.com/`.
4. Remove the old `RemoteForward` and the old formula:

   ```sh
   brew services stop superbrothers/opener/opener
   brew uninstall superbrothers/opener/opener
   ```

Ports that the old daemon forwarded look in use to subway. It leaves them alone
until you close the ControlMaster, so close it again if the old daemon forwarded
ports after step 2.

## Development

```sh
make build test lint
```

`make lint` needs `golangci-lint` and `shellcheck`.

## License

MIT. Inspired by [superbrothers/opener](https://github.com/superbrothers/opener), but shares no code with it.
