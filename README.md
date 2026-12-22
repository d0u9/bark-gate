# bark-gate

Access-control gateway for self-hosted [Bark](https://github.com/Finb/bark-server)
push servers: per-sender tokens and ACLs, recipient audiences that hide device
keys, payload allowlisting, rate limits, and a heartbeat watchdog.

## Why

bark-server's only access control is its path prefix (`url_prefix`), shared by
the whole site, and the device keys themselves. Every sender has to hold both,
one leak means re-registering phones, and there is no way to limit whom a sender
can push to or what it can push.

bark-gate sits in front of bark-server. Each sender gets its own token and a
policy. bark-gate checks the token and the policy, then rewrites the request
into bark-server's batch push endpoint. Senders never see device keys or the
prefix.

The Bark app registers through bark-gate's [App channel](#bark-app), so
bark-gate is the only way into bark-server and bark-server never has to be
reachable from outside.

## Deployment

```text
sender ────┐
           ├─https─> reverse proxy (TLS) ──http──> bark-gate ──http──> bark-server ──> APNs
Bark app ──┘
```

- bark-gate does not terminate TLS. Bind it to loopback or an internal address
  and put a reverse proxy in front. See [Reverse proxy](#reverse-proxy).
- It usually runs on the same machine as bark-server and reaches it over
  loopback.
- bark-gate is the only way into bark-server: senders use pushes and
  heartbeats, the Bark app uses the [App channel](#bark-app). Bind bark-server
  to loopback, or keep it on a Docker network without published ports.
- Keep a random `url_prefix` on bark-server and set it as `upstream.prefix`.
  bark-gate does not need it, but if bark-server is ever exposed by mistake,
  the prefix still has to be known to push.
- Requires bark-server v2.1.9 or later (batch push).

### Deployment notes

- **Without a reverse proxy.** Tokens then travel in clear text. Do this only on
  a network that is already encrypted and trusted, such as WireGuard or
  Tailscale.
- **Docker.** Inside a container, `127.0.0.1` is the container itself. Listen on
  the container's network address, and point `upstream.url` at bark-server's
  container name, not `localhost`. **Never publish bark-server's port**
  (`-p`, `ports:`): published ports listen on every interface and bypass host
  firewalls such as ufw, which exposes bark-server around bark-gate.
- **Least privilege.** Run bark-gate as its own unprivileged user, with the
  config owned by that user and mode `0600`. bark-gate needs no root and no
  capabilities. See [Run with systemd](#run-with-systemd).
- **One instance.** Rate limits and heartbeat state live in each process. With
  heartbeats enabled, run exactly one instance; otherwise a heartbeat reaches
  only one instance and the others report it lost.
- **bark-server basic auth.** If bark-server runs with `--user` and
  `--password`, set `upstream.user` and `upstream.password` to match.
- **No proxy.** Upstream requests do not use `HTTP_PROXY` or `HTTPS_PROXY`.
- **Batch size.** If bark-server runs with `--max-batch-push-count`, every
  audience must be within that limit, or its pushes fail with 502.

## Install

Download a binary from
[GitHub Releases](https://github.com/d0u9/bark-gate/releases). Assets are bare
binaries named `bark-gate_<os>_<arch>`:

- `bark-gate_linux_amd64`, `bark-gate_linux_arm64`
- `bark-gate_darwin_amd64`, `bark-gate_darwin_arm64`

Tags are `v<version>`. GitHub shows a sha256 digest for each asset. Releases
after v0.3.1 also carry a build provenance attestation. To check that this
repository's CI built a binary, run:

```bash
gh attestation verify bark-gate_linux_amd64 --repo d0u9/bark-gate
```

```bash
chmod +x bark-gate_linux_amd64
```

```bash
bark-gate -config /etc/bark-gate/config.yaml
```

```bash
bark-gate -check -config /etc/bark-gate/config.yaml
```

```bash
bark-gate -version
```

`-check` validates the config without starting the server; the exit code
reports the result. With `watchdog.state_file` set, it also checks that the
directory exists and is writable and that an existing state file is readable.

### Run with systemd

[examples/bark-gate.service](examples/bark-gate.service) runs bark-gate as its
own user in a sandbox. Adapt its paths, then:

1. Install the binary as `/usr/local/bin/bark-gate`.
2. Create the user:

   ```bash
   sudo useradd --system --no-create-home --shell /usr/sbin/nologin bark-gate
   ```

3. Give it the config, `/etc/bark-gate/config.yaml`:

   ```bash
   sudo chown bark-gate: /etc/bark-gate/config.yaml
   sudo chmod 0600 /etc/bark-gate/config.yaml
   ```

4. With `watchdog.state_file`, create its directory on persistent storage (see
   [Heartbeat watchdog](#heartbeat-watchdog)). Without it, remove
   `RequiresMountsFor` and `ReadWritePaths` from the unit.

   ```bash
   sudo install -d -o bark-gate -g bark-gate -m 0700 /data/bark-gate
   ```

5. Install the unit as `/etc/systemd/system/bark-gate.service` and start it:

   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now bark-gate
   ```

Logs go to the journal: `journalctl -u bark-gate`. After a config change, run
`sudo systemctl restart bark-gate`.

## Concepts

| Concept | Meaning |
| --- | --- |
| **Principal** | One sender: a program, or one client of one person. Exactly one token |
| **`via`** | Where the token goes: `header` (`Authorization: Bearer`) or `url` (query parameter `k`). A token is invalid in the other position |
| **Audience** | A named set of device keys, such as `alice` for alice's phones. Senders only see audience names |
| **Policy** | Per principal: allowed audiences, forced fields (`set`), rate limit, heartbeat |

Bark's own `group` field controls notification grouping on the phone. In
bark-gate, recipients are always called audiences, never groups.

**Header or url.** URLs leak into browser history, client logs and proxy logs.
Use header tokens for services. Use a separate url token, with a smaller
policy, only for clients that can take nothing but a URL (simple iOS Shortcuts,
"Bark notification" settings in other apps). If one person needs both, configure
two principals. Replacing a leaked url token leaves header tokens untouched.

## Configuration

One YAML file. bark-gate only reads it; it never generates, rotates or stores
secrets. The file contains secrets: set its mode to `0600`; bark-gate warns at
startup and in `-check` when group or others can access it. Config changes
take effect after a restart; there is no hot reload.

```yaml
listen: 127.0.0.1:8090

upstream:
  url: http://127.0.0.1:8081
  prefix: EXAMPLEPREFIX          # optional; bark-server's url_prefix, without slashes
  timeout: 10s
  # user: EXAMPLEUSER            # optional; bark-server --user / --password
  # password: EXAMPLEPASSWORD0000

app:                             # optional; the App channel for the Bark app
  key: EXAMPLEAPPKEY0000000000000000000
  rate: 30/min                   # optional; this is the default

limits:                          # optional; these are the defaults
  title: 256
  subtitle: 256
  body: 3072

log:                             # optional
  level: info                    # optional; debug, info or warn; this is the default

watchdog:                        # optional
  state_file: /data/bark-gate/watchdog.json  # optional; omit to keep state in memory only

# Optional: prefix titles sent to a named audience.
audience_title_prefixes:
  alice: "🔧"

audiences:
  alice: [EXAMPLEDEVICEKEY1, EXAMPLEDEVICEKEY2]
  bob:   [EXAMPLEDEVICEKEY3]
  home:  [EXAMPLEDEVICEKEY1, EXAMPLEDEVICEKEY2, EXAMPLEDEVICEKEY3]

principals:
  host-a-monitor:
    token: EXAMPLETOKENHEADER0000000000000000
    via: header
    audiences: [alice]
    set: {level: timeSensitive, group: monitor}
    rate: 30/min
    heartbeat:
      timeout: 45m
      notify: [alice]
      set: {level: timeSensitive, group: monitor}
      lost_title: "Host A offline"       # optional
      restored_title: "Host A online"    # optional
  bob-shortcut:
    token: EXAMPLETOKENURL00000000000000000000
    via: url
    audiences: [bob]
    rate: 10/min
```

| Key | Meaning |
| --- | --- |
| `listen` | Address to listen on. Use loopback or an internal address |
| `upstream.url` | bark-server base URL |
| `upstream.prefix` | bark-server's `url_prefix`, without slashes. Recommended, as a second layer; leave out only if bark-server has none |
| `upstream.user`, `upstream.password` | Optional bark-server basic auth; both or neither. The password is a secret |
| `upstream.timeout` | Timeout for each upstream request |
| `app.key` | Optional. Enables the App channel; at least 22 random characters, different from every token |
| `app.rate` | Global rate limit of the App channel; default `30/min` |
| `limits.title`, `limits.subtitle`, `limits.body` | Maximum field sizes in UTF-8 bytes |
| `audiences.<name>` | Device keys of one audience; must not be empty |
| `audience_title_prefixes.<name>` | Optional literal title prefix for an existing audience |
| `principals.<name>.token` | The principal's token; at least 22 characters, unique |
| `principals.<name>.via` | `header` or `url` |
| `principals.<name>.audiences` | Audiences this principal may push to |
| `principals.<name>.set` | Fields forced onto every push; keys: `level`, `group`, `sound`, `icon`, `url` |
| `principals.<name>.rate` | Token bucket such as `30/min` or `5/s`; omit for no limit |
| `principals.<name>.heartbeat.timeout` | Silence longer than this is "lost"; at least `1m` |
| `principals.<name>.heartbeat.notify` | Audiences alerted on loss and recovery |
| `principals.<name>.heartbeat.set` | Fields forced onto watchdog alerts |
| `principals.<name>.heartbeat.lost_title` | Optional title for the loss alert |
| `principals.<name>.heartbeat.restored_title` | Optional title for the recovery alert |
| `log.level` | Optional. Lowest level logged: `debug`, `info` or `warn`; default `info`. Warnings are always logged. Requests are logged at `info`, failed ones (502) at `warn` |
| `watchdog.state_file` | Optional. File that keeps watchdog state across restarts; its directory must exist and be writable. Omit to keep state in memory only |

`level` accepts `active`, `timeSensitive` and `passive`; `critical` is accepted
only when written explicitly in a policy.

**Why the body limit is 3072.** APNs rejects notifications over 4096 bytes, and
bark-server does not check the size before sending. Its payload also carries
the sound, category, group and every extension field, and JSON escaping can
make text longer. Raising the limits lets long pushes fail at APNs with 502.

**Validation.** bark-gate refuses to start if any rule fails, and names the item
and key without printing secret values:

- audience and principal names match `[a-z0-9-]`;
- audiences are not empty; every referenced audience exists;
- tokens are present, unique and at least 22 characters;
- `app.key`, if `app` is present, is at least 22 characters from
  `A-Z a-z 0-9 - . _ ~` and differs from every token;
- `upstream.url` has no credentials, query or fragment, and
  `upstream.prefix` is one path segment of `A-Z a-z 0-9 - . _ ~`;
- `upstream.prefix` and `upstream.password` differ from each other, from every
  token and from `app.key`;
- the file holds a single YAML document;
- no token, `app.key`, `upstream.password` or `upstream.prefix` still contains
  `EXAMPLE`: the placeholders in this README and in `examples/` are public, so
  `-check` and startup refuse them;
- `via` is `header` or `url`;
- `set` keys are allowed and `level` values are valid;
- `heartbeat.timeout` is at least 1 minute;
- `limits` values are positive integers;
- unknown keys are errors, so typos never pass silently.

**Tokens** must come from a random generator with at least 128 bits of
entropy. Because such tokens cannot be guessed, bark-gate does not rate-limit
failed authentication and makes no decisions by IP.

## HTTP interface

### Push

Header token, POST only:

```text
POST /push/<audience>
Authorization: Bearer <token>
Content-Type: application/json

{"title": "Disk", "body": "host-a: /var at 91%", "subtitle": "warning"}
```

Url token, GET or POST:

```text
GET  /push/<audience>?k=<token>&title=Disk&body=host-a%3A%20%2Fvar%20at%2091%25
POST /push/<audience>?k=<token>          (JSON body as above)
```

- Only `title`, `body` and `subtitle` are accepted; `body` is required. Any
  other field (`device_keys`, `level`, `group`, `url`, `sound`, ...) is dropped
  without an error and counted in the log.
- Fields are limited in UTF-8 bytes by `limits` (default 256 / 256 / 3072).
  Longer values are rejected with 400, never truncated. The whole request body
  is capped at 16 KiB.
- The policy's `set` fields are applied last; senders cannot override them.
- POST bodies need media type `application/json`; parameters such as
  `charset=utf-8` are fine.
- Query values are decoded like Go's `net/url`: percent-encoded UTF-8, and `+`
  means a space. Encode a literal `+` as `%2B`.

### Heartbeat

```text
POST /heartbeat
Authorization: Bearer <token>
```

```text
GET /heartbeat?k=<token>
```

Only principals with a `heartbeat` policy may call it. Method rules are the
same as for push.

### Health

`GET /healthz` returns `ok`. It needs no token, does not check bark-server, and
reveals no configuration.

### Responses

| Status | Meaning |
| --- | --- |
| 200 `{"ok":true}` | Push accepted by bark-server for every device |
| 204 | Heartbeat recorded |
| 400 | Invalid JSON, a field that is not a string, missing `body`, or a field over its limit |
| 404 (empty) | Any authentication or authorization failure |
| 405 | Wrong method for this token's `via` |
| 413 | Request body over 16 KiB |
| 415 | POST without media type `application/json` |
| 429 | Rate limit exceeded |
| 502 (empty) | bark-server failed, timed out, or rejected any device; the log record has the reason in `error` |

Every authentication and authorization failure returns the same empty 404,
whatever the cause: no token, both an `Authorization` header and `k`, an
`Authorization` header that is not `Bearer`, a query string that is not
validly encoded, a wrong token, a token in the wrong position, an audience that is unknown or not granted, or a
principal without heartbeat permission calling `/heartbeat`. The response does
not say which check failed. 400, 405, 413, 415 and 429 are only returned after
authentication succeeds.

bark-gate never passes bark-server's response through. If any device in the
audience fails, for example an unknown device key, the whole push counts as
failed and returns 502. There are no retries; the sender decides whether to
resend.

Every response carries `Cache-Control: no-store`.

### App channel

```text
GET /app/<app_key>/ping
GET /app/<app_key>/register?<query>
```

Only these two, for the Bark app; see [Bark app](#bark-app). bark-gate
forwards them to bark-server with the query unchanged and returns bark-server's
status code and body as they are, because the app reads its device key from the
body. More than `app.rate` requests return 429; an unreachable bark-server
returns an empty 502. Everything else under `/app/`, a wrong key, and a config
without `app` get the same empty 404 as any other denial.

## Heartbeat watchdog

A path nobody uses can break without anyone noticing. A principal with a
`heartbeat` policy is expected to call `/heartbeat` at least once per
`timeout`.

- bark-gate checks every `min(1m, timeout / 4)`.
- It pushes once when a principal goes silent and once when it comes back; no
  repeats, no escalation. The default alert bodies are:
  - `host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z`
  - `host-a-monitor: heartbeat restored, last seen 2026-01-02T04:10:00Z`
- Set `lost_title` and `restored_title` under a principal's `heartbeat` to
  customize either alert independently. A non-empty title changes that alert's
  body to two lines, for example `Timeout: 45m0s` and
  `Last heartbeat: 2026-01-02T03:04:05Z`. Omit a title or set it to an empty
  string to retain the default body for that alert. On recovery, the timestamp
  is the heartbeat that restored the principal.
- If the alert push fails, the alert is queued and retried on every check
  until it is sent, in order. Alerts can be delayed by an upstream outage, but
  not lost, even if the principal recovers before bark-server does.
- If bark-server delivers an alert to some devices but rejects others, the
  alert counts as sent and is not repeated; the rejection is logged. Fix the
  stale device key in the config.
- Alerts to several audiences use deduplicated device keys and one push per
  distinct audience title prefix. If one of these pushes fails, only that push
  is retried. A device in multiple audiences uses the first audience in `notify`. The prefix is applied to the alert title, including a
  custom title, and is the entire title if the alert has no custom title.
- Heartbeats and pushes have separate rate limit buckets, both at the
  principal's `rate`.

- Every state change, failed alert, partial delivery and late success is
  logged with `principal`, `audiences`, `alert` and `last_seen`; device keys
  are never logged.

**Restarts.** On start, every healthy principal is treated as if it had just
sent a heartbeat, so a restart never causes a false alarm; downtime during the
restart is not its fault. Principals added to the config start the same way;
removed ones are no longer checked.

Without `watchdog.state_file`, state lives in memory only: a principal that
was lost before the restart counts as healthy again, so its `restored` alert
never comes, and a lost one is reported only after another full `timeout`.

Put the state file on persistent storage, not on the operating-system disk
(root, `/var`, `/home`) or a container's writable layer, where a reinstall or
a new container loses it. Check which partition and disk hold the path, and
record all three. `/data` in the example stands for such storage.

With `watchdog.state_file`, bark-gate saves which principals are lost and
which alerts are still queued:

- A principal lost before the restart stays lost, and its first heartbeat
  after the restart sends `restored`.
- Alerts queued during an upstream outage are sent after the restart.
- Removed principals are dropped from the file at the first check.
- A missing or read-only directory, or a state file that cannot be read,
  stops startup and fails `-check`. A missing file means no saved state. A
  corrupt file is logged as a warning and treated as missing.
- The file is replaced atomically through a temporary file next to it, named
  after it with a `.tmp-` suffix, so its directory must be writable. A failed
  save is logged and retried at the next check.

## Bark app

With `app.key` set, the Bark app talks to bark-gate instead of bark-server.

**Server address.** In the app, add the server
`https://push.example.com/app/<app_key>`, without a trailing slash. The app
registers there at every launch and shows the device key it received.

**What stops working in the app.** The app's own pushes use bark-server's push
endpoints, which bark-gate never forwards:

- the test push on the home screen and the example push links;
- the Shortcuts actions that send a push;
- the Apple Watch test push.

Send such pushes through bark-gate instead: give the shortcut or client a
url-token principal (see [Push](#push)).

**Remove servers you do not use**, including the default
`https://api.day.app`. Every server in the list receives the phone's device
token at each launch.

### Migrating from a public bark-server

If the app used to register with bark-server directly, switch without changing
any device key. Pushes keep working throughout, because bark-gate's audiences
keep the existing device keys and bark-server's database stays as it is.

1. Add `app` to the bark-gate config, keep `upstream.prefix` equal to
   bark-server's current `url_prefix`, and restart bark-gate.
2. Change the reverse proxy: route `/app/` to bark-gate and remove every route
   to bark-server.
3. **Only after step 2**, on each phone:
   1. add the server `https://push.example.com/app/<app_key>`;
   2. on that server, use **Reset Key** and enter the phone's existing device
      key;
   3. delete the old server.

When a server is deleted, the app first sends the token `deleted` for that
server's key to the server's address. After step 2 the old address returns
404, so this does nothing.

> **Warning:** do not delete the old server before step 2. bark-server would
> receive `deleted` for the device key, and that phone would stop getting
> pushes until it registers the key again.

## Reverse proxy

Any reverse proxy works if it meets these requirements. Details, reasons and
tested Caddy and nginx configs are in
[docs/reverse-proxy.md](docs/reverse-proxy.md).

- Route only `/push/`, `/heartbeat`, `/app/` and optionally `/healthz` to
  bark-gate.
- Route nothing to bark-server: its `/push`, legacy `/<device_key>/...` and
  `/mcp` endpoints push without bark-gate. Keep it on loopback.
- Log the path without the query, in every log the proxy writes, error logs
  included. Log every `/app/` path as a placeholder, and do not log the
  proxy's own 404s, whose paths can hold device keys. Never log
  `Authorization`.
- Allow request lines and bodies of at least 16 KiB (nginx needs
  `large_client_header_buffers 4 16k`), set the read timeout above
  `upstream.timeout`, and do not cache or retry push requests.
- Rate-limit abusive clients at the proxy if needed: bark-gate does not
  rate-limit failed authentication, and logs every request.

## Logging

bark-gate writes one JSON object per line to stderr. Each request logs time,
principal, audience, method, path without query, status, `duration_ms`
(milliseconds, with two decimals) and the number of dropped fields. Startup, shutdown, failed
watchdog alerts and errors from Go's HTTP server are logged the same way.

It never logs tokens, `k`, device keys, `upstream.prefix`, `upstream.password`,
`app.key`, device tokens, bark-server's responses or push content. Failed
authentication logs an empty principal. Paths outside bark-gate's routes are
logged as `<other>`, since old links to bark-server's `/<device_key>/...`
routes carry device keys. App channel paths are logged as
`/app/<redacted>/ping` or `/app/<redacted>/register`, and any other path under
`/app/` as `/app/<redacted>/<redacted>`, because the app's test push puts device
keys there.

## Security model

**What bark-gate protects against**

- **A compromised sender.** Only that sender's token leaks. An attacker can push
  only within its policy: its audiences, with its forced fields, at its rate.
  Replacing that one token in the config and restarting stops it; the old token
  stops working immediately.
- **Senders learning device keys or the prefix.** They never receive them.
- **Senders changing notification behavior.** Fields outside `title`, `body`
  and `subtitle` are dropped, and policy fields are forced.

**What it does not protect against**

- **A compromised bark-gate or bark-server host.** Everything is lost.
  bark-server's database holds the device tokens, and the APNs signing key is
  public in bark-server's source, so an attacker can push directly, bypassing
  bark-gate.
- **A reverse proxy that exposes bark-server.** Any route to bark-server lets
  anyone who finds it push around bark-gate.
- **Strangers registering.** Anyone with `app.key` can register a device and
  get a device key. That device still receives nothing from bark-gate, which
  pushes only to the device keys in its audiences. `app.rate` limits how fast
  they can fill bark-server's database, but they can also use up `app.rate`
  and block your phones' registrations meanwhile; a phone whose APNs token
  changed then keeps its old one until it registers again. If `app.key`
  leaks, replace it in the config and in the server address on every phone.
- **Registration takeover.** Registering with an existing device key and a new
  device token replaces that key's binding. Anyone with `app.key` and one of
  your device keys can redirect that phone's pushes to their own device, or
  stop them with the token `deleted`. bark-gate cannot tell this from the
  phone's own registration at every launch. Keep device keys secret from
  everyone; bark-gate keeps them away from senders.
- **Accidental url token pushes.** Link previews and browser prefetch open URLs
  on their own. A url-mode GET push link pasted into a chat app can send a push
  once. Treat url-mode push links as live triggers.
- **Leaked heartbeat tokens.** Whoever holds a principal's heartbeat token can
  keep sending heartbeats for it, so a dead host is never reported lost. Use
  header tokens for heartbeats where possible, and treat a url heartbeat link
  like a password.
- **Leaks through the reverse proxy.** Proxy logs, CDN logs and error logs can
  record url tokens and push content. Filter them as described above, and
  prefer header tokens.
- **Multiple instances.** Rate limits and heartbeat state are per process.

## Development

```bash
go vet ./...
```

```bash
go test -race ./...
```

See [AGENTS.md](AGENTS.md) and
[docs/development.md](docs/development.md) for project rules and [docs/spec.md](docs/spec.md)
for the full v1 specification.

## Security

Report vulnerabilities privately; see [SECURITY.md](SECURITY.md).

## License

See [LICENSE](LICENSE).
