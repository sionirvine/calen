# Calen Web

Calen in a browser: the same calendar as the desktop app, for one person, on your own
server. One Go program with the page built in; it keeps a copy of your events in SQLite
and syncs with your CalDAV server.

- Day, Week and Month views, with drag to move, resize and create
- Drop images on an event (or paste them, or use *Add image*); img.felixadr.com, ImgBB or S3
- Quick add (`N`), search and commands (`Ctrl+P`, `/`, `>`), undo (`Ctrl+Z`)
- A phone layout you can add to the home screen, and push reminders

The desktop app and Calen Web don't talk to each other. Connect both to the same CalDAV
server and a change in one shows up in the other after its next sync (at most 5 minutes).
Events in the desktop app's *On this computer* calendar aren't on CalDAV, so they don't
appear here.

## Install with Podman

You need Podman 4.6 or newer with systemd, and Traefik or a tunnel for HTTPS. The commands
below are for root. To run it as your own user, leave out `sudo`, use `systemctl --user`,
put the file in `~/.config/containers/systemd/`, and run `loginctl enable-linger` once.

1. **Store the password of your mail account.** Calen Web has no password of its own: to
   sign in, you enter your email address and then the 7-digit code it mails you.

   ```bash
   read -rsp 'SMTP password: ' P; echo
   printf '%s' "$P" | sudo podman secret create calen_smtp_password -
   unset P
   ```

2. **Create the key** that encrypts your CalDAV password and image keys in the database:

   ```bash
   openssl rand -hex 32 | sudo podman secret create calen_key -
   ```

3. **Copy [`deploy/calen-web.container`](deploy/calen-web.container)** to
   `/etc/containers/systemd/` and fill in `CALEN_EMAILS` (who may sign in) and the
   `CALEN_SMTP_…` lines. If your address isn't `calen.felixadr.com`, change it in both
   places. Then start it, and let it send you a test message:

   ```bash
   sudo systemctl daemon-reload
   sudo systemctl start calen-web
   sudo podman exec calen-web /calen-web test-email
   ```

   If the image can't be downloaded, it is still private: new packages on ghcr.io start that
   way. Make it public once under *Package settings* on GitHub, or run `podman login ghcr.io`.
   Anything else that goes wrong is in `sudo journalctl -u calen-web`.

   It also starts at boot; Quadlet files don't need `systemctl enable`.

4. **Give it an HTTPS address** (next section), open it, sign in, and connect your CalDAV
   server. Use an app password if your server has them.

### HTTPS

Calen Web speaks plain HTTP on port 8080 and must be reached over HTTPS.

- **Traefik that reads container labels:** the labels are already in the `.container` file.
  Set `Network=`, the entry point and the certificate resolver to yours.
- **Traefik with a file provider:** start from
  [`deploy/traefik-dynamic.yml`](deploy/traefik-dynamic.yml).
- **A tunnel** (such as `cloudflared`) on the same machine: point `calen.felixadr.com` at
  `http://127.0.0.1:8080`.

Two things to know:

- Traefik 3 stops reading a request after 60 seconds, which can cut off large uploads from a
  slow phone connection. To allow more time, raise it in Traefik's static configuration:

  ```yaml
  entryPoints:
    websecure:
      transport:
        respondingTimeouts:
          readTimeout: 10m
  ```

- Sign-in attempts are counted per visitor address, taken from the last entry of
  `X-Forwarded-For`. With a tunnel *and* Traefik in a row, everyone may share one address, so
  someone else's attempts could make you wait too. You stay signed in where you already are.

## Signing in

- Only the addresses in `CALEN_EMAILS` get a code. Any other address gets the same answer on
  the page but no email, so the page doesn't reveal who may sign in.
- A code works once, for 10 minutes, for 3 tries, and only in the browser that asked for it.
- One visitor can ask for 5 codes in 15 minutes, and one address gets at most 6 an hour.
  Someone who knows your address could use those up and keep you from signing in for a while.
- You stay signed in, also after closing the browser and after updates, until you sign out or
  don't visit for 400 days, the longest browsers allow. The sign-out button is at the bottom
  of the sidebar. *Settings → Sign out everywhere* also covers a lost phone, and stops its
  reminders. Taking an address off the list signs it out too.
- Whoever can read your mail can sign in, so protect that account with two-step verification.
- If your mail provider offers app passwords, use one for `calen_smtp_password`, so your main
  password isn't on the server.

## Updates

The `.container` file follows `:latest`. To install new versions every night:

```bash
sudo systemctl enable --now podman-auto-update.timer
```

`sudo podman auto-update` does it right away. To stay on one version, put its number in
`Image=`, for example `calen-web:1.0.0`.

## Backup

Your events are on the CalDAV server. The `calen-data` volume holds the cache, settings,
connected account, and changes that haven't synced yet:

```bash
sudo systemctl stop calen-web
sudo podman volume export calen-data -o calen-data.tar
sudo systemctl start calen-web
```

Keep `calen_key` with it: without that key the saved passwords can't be read, and you'd
connect your accounts again.

## Reminders

Turn on *Settings → Notifications on this device* on each device that should get them.
Reminders come up to 20 seconds after their time, and not at all if the server was down for
more than 10 minutes.

- **iPhone and iPad:** first add Calen to the Home Screen (*Share → Add to Home Screen*) and
  open it from there. Apple shows no Join or Snooze buttons.
- On a PC that runs the desktop app, leave this off, or you get every reminder twice.

## Settings

| Variable | Default | |
|---|---|---|
| `CALEN_BASE_URL` | required | Public address. `http://` works only for `localhost` |
| `CALEN_EMAILS` | required | Addresses that may sign in, separated by commas |
| `CALEN_SMTP_HOST` | required | Mail server that sends the codes |
| `CALEN_SMTP_PORT` | `587` | `465` uses TLS from the start, others STARTTLS |
| `CALEN_SMTP_USER` | | Login name; leave out if the server needs none |
| `CALEN_SMTP_PASSWORD_FILE` | `/run/secrets/calen_smtp_password` | |
| `CALEN_SMTP_FROM` | `CALEN_SMTP_USER` | Sender address |
| `CALEN_LISTEN` | `:8080` | Address to listen on |
| `CALEN_DATA` | `/data` | Folder for the database |
| `CALEN_KEY_FILE` | `/run/secrets/calen_key` | At least 32 random characters |

## Development

Go 1.26 is all you need; the page has no build step.

```bash
cd web
go test ./...
openssl rand -hex 32 > /tmp/calen-key
pip install aiosmtpd && python -m aiosmtpd -n -l 127.0.0.1:2525 &   # prints the codes
CALEN_BASE_URL=http://localhost:8080 CALEN_LISTEN=127.0.0.1:8080 CALEN_DATA=/tmp/calen \
  CALEN_KEY_FILE=/tmp/calen-key CALEN_EMAILS=me@example.com CALEN_SMTP_FROM=calen@example.com \
  CALEN_SMTP_HOST=127.0.0.1 CALEN_SMTP_PORT=2525 go run . serve
```

Tests against a real CalDAV server and S3 bucket:

```bash
CALEN_TEST_DAV="http://127.0.0.1:5232/,user,pass" go test ./internal/dav -run TestLive -v
CALEN_TEST_S3="http://127.0.0.1:9000,bucket,key,secret" go test ./internal/images -run TestLive -v
```

Build the image yourself with `podman build -t calen-web -f web/Containerfile web` from the
repository root.

```
main.go            commands and settings
internal/cal       ICS, events, recurrence, quick add, links, image block (port of calen-core)
internal/store     SQLite: cache, waiting changes, undo, encrypted passwords (calen-store)
internal/dav       CalDAV client, sync, schedule (calen-sync)
internal/images    img.felixadr.com, ImgBB, S3 (calen-images)
internal/agenda    events of a period, search, settings
internal/alerts    reminders and Web Push
internal/mail      sends the sign-in codes
internal/server    sign-in, API, live updates
static             the page: Preact + htm, no build step
deploy             Podman Quadlet and Traefik examples
```

`internal/cal` and the desktop app's `crates/calen-core` must read and write events the same
way. When you change one, change the other, tests included.

**Releasing:** push a tag `web-vX.Y.Z`. `.github/workflows/web.yml` tests it and publishes
`ghcr.io/sionirvine/calen-web:X.Y.Z` and `:latest`, for amd64 and arm64. Merges to `main`
publish `:edge`.
