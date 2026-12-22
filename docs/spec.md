# bark-gate specification

> Access-control gateway for self-hosted Bark push servers: per-sender tokens
> and ACLs, recipient audiences that hide device keys, payload allowlisting,
> rate limits, and a heartbeat watchdog.

## 0. This repository is public

Code, tests, fixtures, docs, examples, and commit messages use only reserved or
obviously fictitious values:

- Domains: `example.com` / `example.net` / `.test`;
- Addresses: `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `2001:db8::/32`;
- People and hosts: `alice`, `bob`, `host-a`.

Device keys and tokens are always obviously fake strings, such as
`EXAMPLEDEVICEKEY1`. Never commit any value from a real deployment. Create an
`AGENTS.md` in the repository and write this rule into it.

## 1. Background

[bark-server](https://github.com/Finb/bark-server) is the open-source server for
the Bark iOS app. It forwards pushes to Apple APNs. Its own access control has
only two parts:

- **The path prefix `url_prefix`**: every endpoint is mounted under it, so it
  acts as one key shared by the whole site.
- **The device key**: anyone who knows a phone's device key can push to that
  phone.

It has no per-sender accounts, ACLs, rate limits, or field restrictions. As a
result:

- Every sender must hold the device keys and the prefix;
- One leak means re-registering on the phones;
- There is no way to limit whom a sender can push to, or what it can push.

bark-gate sits in front of bark-server. It lets through only authorized requests
and rewrites them into bark-server's batch push endpoint. A sender holds only its
own token and never sees device keys or the prefix.

## 2. Deployment

```text
sender ────┐
           ├─https─> reverse proxy (TLS) ──http──> bark-gate ──http──> bark-server ──> APNs
Bark app ──┘
```

- bark-gate does not handle TLS. It listens only on a loopback or internal
  address. A reverse proxy in front (for example Caddy) terminates TLS.
- It usually runs on the same machine as bark-server and talks to it over
  loopback.
- Since v0.2, bark-gate is the only way into bark-server. Senders use the push
  and heartbeat endpoints (§4); the Bark app registers devices through the App
  channel (§16). The reverse proxy routes only to bark-gate, and bark-server
  listens on loopback only, or on a Docker network without published ports.
  Keeping a random `url_prefix` is still recommended as a second layer.

## 3. Concepts

| Concept | Meaning |
| --- | --- |
| **Principal** | One sender: a program, or one client of one person. A principal has exactly one token |
| **How the token is used (`via`)** | Either `header` or `url`. A header token is valid only in `Authorization: Bearer`; a url token is valid only in the query parameter `k`. In the other position it is always invalid |
| **Audience** | A named set of device keys, for example `alice` for alice's two phones. Senders see only audience names |
| **Policy** | Set on the principal: which audiences it may push to, which fields are forced, its rate limit, and whether it requires heartbeats |

**Naming**: this is deliberately not called a "group". A Bark push has a `group`
field that controls how notifications are grouped on the phone. In this document
`group` always means that Bark field; recipients are always called audiences.

**Why separate header and url**

- URLs leak easily: into browser history, client logs, and the reverse proxy's
  access log.
- Some clients can only take a URL, such as simple iOS Shortcuts and the
  "Bark notification" settings in various apps.
- Rules:
  - Long-running services use header tokens.
  - Clients that can only take a URL use a separate url token with smaller
    permissions.
  - When a url token leaks, only that token is replaced; header tokens are
    unaffected.
- "One token and one `via` per principal" is deliberate: when the same person
  needs both header and url, configure two principals. An external config
  generator then needs only one secret per principal, with no "one account, two
  secrets" case.

## 4. HTTP interface

### Authentication order

Every request that needs authentication is processed in this order:

1. **Extract the credential.**
   - Only `Authorization: Bearer <token>` and the query parameter `k` count.
   - If both are present, or neither is: return 404.
2. **Find the principal.**
   - Compare against every principal's token in constant time
     (`crypto/subtle`). Finish all comparisons before deciding; never exit early
     on a match.
   - Alternatively, look up the token's sha256 digest in a table. Never use the
     raw token as a map key, because lookup time would leak the token's prefix.
   - No principal found: return 404.
3. **Check `via`.** The position of the credential must match the principal's
   `via`; otherwise return 404.
4. **Check the ACL**: the audience exists, is within the granted set, and the
   principal has heartbeat permission where needed. On failure return 404.

Authentication must finish before the ACL check. If audience existence were
checked first, an unauthenticated caller could tell from response timing which
audience names exist.

Every authentication or ACL failure returns **404** with an empty body. The 404
must not reveal which check failed, and neither may the response time.

### Push

```text
POST /push/<audience>
Authorization: Bearer <token>        # via: header
Content-Type: application/json

{"title": "...", "body": "...", "subtitle": "..."}
```

```text
GET  /push/<audience>?k=<token>&title=...&body=...  # via: url only
POST /push/<audience>?k=<token>                     # via: url, body as above
```

- **Methods**
  - The header mode accepts only POST.
  - The url mode accepts GET and POST.
  - Any other method returns 405. 405 is decided after authentication, so
    unauthenticated requests cannot probe the interface.
- **The GET risk**: link previews and browser prefetch visit URLs automatically.
  A url-mode GET push link pasted into a chat app may be triggered once. This is
  an inherent cost of the url mode and must be written in the README.
- **Content-Type**: a POST must have media type `application/json`; parameters
  such as `charset=utf-8` are accepted (parse with `mime.ParseMediaType`). Any
  other type returns 415.
- **Malformed input**: a body that is not a JSON object, or a `title`, `body`
  or `subtitle` that is not a string, returns 400.
- **Field allowlist**: only `title`, `body`, and `subtitle` are accepted.
  - Every other field is dropped without an error, and the drop is counted in
    the log.
  - Dropped fields include: `device_key`, `device_keys`, `level`, `url`, `call`,
    `sound`, `icon`, `group`, `ciphertext`.
  - `body` is required.
  - Length is measured in UTF-8 bytes, with limits configurable under
    `limits` (§7): by default `title` and `subtitle` 256 bytes each, `body`
    3072 bytes. Over the limit returns 400; values are never truncated.
  - Why 3072: APNs rejects payloads over 4096 bytes, and bark-server does not
    check the size itself. Its payload also carries `aps` keys, `sound`,
    `category`, `thread-id` and every extension field, and JSON escaping can
    grow the text. Larger limits make long pushes fail at APNs with 502.
- **Audience title markers**: the optional `audience_title_prefixes` map
  names existing audiences and provides literal title prefixes. The gateway
  inserts a space before a non-empty title and preserves the subtitle and body.
  The same rule applies to watchdog notifications. For a watchdog notification
  with overlapping audiences, the first configured audience for a device wins.
- **Forced fields**: the `set` in the principal's policy (for example
  `level: timeSensitive`, `group: monitor`) is filled in by bark-gate and cannot
  be overridden by the sender.
  - The keys allowed in `set` are an allowlist; in v1: `level`, `group`,
    `sound`, `icon`, `url`.
  - `url` appears both in "dropped" and in the `set` allowlist. This is not a
    contradiction: the sender cannot set it, the policy can.
  - `level` may only be `active`, `timeSensitive`, or `passive`. The value
    `critical` is allowed only when the policy explicitly sets it.
- **Body limit**: 16 KiB; over the limit returns 413.
- **Success**: returns 200 with the body `{"ok":true}` only. bark-server's
  response is not passed through.
- **Upstream failure**: returns 502 with an empty body, without passing through
  the upstream error. See §6 for the rules.
- **Caching**: every response, including 404 and `/healthz`, carries
  `Cache-Control: no-store`, so a caching proxy or CDN never answers a GET push
  from cache.

### Heartbeat

```text
POST /heartbeat
Authorization: Bearer <token>        # via: header
GET  /heartbeat?k=<token>            # via: url
```

- Only principals whose policy has `heartbeat` may call it; others get 404.
- Success returns 204 and records the principal's last heartbeat time.
- The header mode accepts only POST; the url mode accepts GET and POST, as for
  push.

### Health check

`GET /healthz`: no authentication. Returns only bark-gate's own status (`ok`).
It does not check the upstream and reveals no configuration.

## 5. Heartbeat watchdog

bark-gate has a built-in heartbeat check and needs no external cron job. The
problem it solves: an external path that nobody normally uses can break without
anyone noticing.

- **Configuration**: each principal with `heartbeat` sets:
  - `timeout`: after this long without a heartbeat, the principal is lost. Must
    be at least 1 minute.
  - `notify`: which audiences to push to on loss and recovery; may list several.
  - `lost_title`: optional literal title for the loss alert.
  - `restored_title`: optional literal title for the recovery alert.
- **Check interval**: the smaller of 1 minute and `timeout / 4`. Not
  configurable.
- **Push only on state change**:
  - One push when the state changes from healthy to lost.
  - One push when the state changes from lost to restored.
  - No repeated reminders. v1 has no escalation levels.
- **No lost alerts on push failure**: each state change queues its alert, and
  the alert stays queued until its push succeeds; queued alerts are sent in
  order on later checks. An alert sent as several pushes, one per title prefix,
  retries only the pushes that failed. Order holds per title prefix: a failing
  push does not hold back later alerts to the others. During an upstream outage
  alerts are delayed, never lost, even if the state changes back before
  bark-server recovers.
- **No repeats on partial delivery**: if bark-server delivered the alert to
  some device keys but rejected others (§6), in one push or across the pushes
  of one alert, the alert counts as sent and is not repeated; the failure is
  logged. Repeating a push would alert its working devices again on every
  check. A push that failed in any other way, such as a timeout, is retried.
- **Default text**: an alert whose configured title is absent or empty has an
  English body with the principal name and last heartbeat time in UTC RFC 3339,
  for example
  `host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z`. On recovery:
  `host-a-monitor: heartbeat restored, last seen 2026-01-02T04:10:00Z`, where
  the time is the heartbeat that restored it.
- **Custom text**: a non-empty `lost_title` or `restored_title` becomes the
  title of its corresponding alert. Its body consists of two lines:
  `Timeout: 45m0s` (the configured duration, in Go duration format) and
  `Last heartbeat: 2026-01-02T03:04:05Z` (the last heartbeat time in UTC
  RFC 3339). The two title settings are independent. On recovery, the time
  is the heartbeat that restored the principal.
- **Several audiences**: merge and deduplicate the device keys of those
  audiences first, then send once per distinct title prefix (§4). For a shared
  device, use the prefix of the first audience in `notify`. A prefix is also
  applied to a custom title.
- **`set`**: watchdog pushes use `heartbeat.set`, configured separately from the
  principal's own push `set`.
- **Logging**: every state change is logged at INFO with `msg`
  (`heartbeat lost` or `heartbeat restored`), `principal`, `audiences` (the
  `notify` names), `alert` and `last_seen` (UTC RFC 3339). The first failed
  send of an alert is logged at WARN as `watchdog alert failed`, a partial
  delivery at WARN as `watchdog alert partially delivered`, and the success of
  an alert that failed earlier or was queued over a restart at INFO as
  `watchdog alert sent`. Device keys are never logged.
- **Restarts**: at process start, every principal is treated as having just
  sent a heartbeat, so the grace period equals its `timeout`. A restart
  therefore raises no false alarms, and downtime during it is not counted.
  Config changes require a restart; new principals also start their grace
  period at startup, and removed principals are no longer checked.
- **State file** (`watchdog.state_file`, optional): without it, state is kept
  only in memory, and a principal lost before a restart counts as healthy
  after it, so its restored alert never comes; write this in the README. With
  it, no database is used; one JSON file holds, for each principal that is
  lost or has queued alerts, whether it is lost, its last heartbeat while
  lost, and its queued alerts, each with the title prefixes it has already
  been delivered to. It never holds device keys.
  - At startup a lost principal stays lost until its first heartbeat after
    the restart, which sends restored, even if a longer `timeout` would now
    cover its last heartbeat or the clock is behind the saved time. Queued
    alerts are sent in order as before. Healthy principals start their grace period as above. Saved principals
    that are no longer configured are dropped and removed from the file at
    the first check.
  - A missing file is no saved state. An invalid file is logged at WARN and
    treated as missing; startup continues. Startup and `-check` both refuse
    a directory that is missing, is not a directory or does not accept new
    files (checked by creating and removing a temporary file), and a file
    that exists but cannot be read; the error names the path. Neither
    creates the directory.
  - The file is written only after a check that changed the state, by writing
    a temporary file in the same directory (named after the state file with a
    `.tmp-` suffix, mode 0600), syncing it and renaming it over the state file.
    A failed write is logged at WARN and retried at the next check.
- **Single instance**: heartbeat state is per process. With several instances,
  a heartbeat reaches only one of them and the others report it lost. A
  deployment that uses heartbeats runs exactly one instance. Write this in the
  README.

## 6. Calling bark-server

```text
POST <upstream.url>[/<upstream.prefix>]/push
Content-Type: application/json
Authorization: Basic <base64(upstream.user:upstream.password)>   # only if configured

{"device_keys": ["<key1>", "<key2>"], "title": "...", "body": "...", "level": "...", "group": "..."}
```

- With an empty `upstream.prefix` (bark-server runs without `url_prefix`),
  the path is `<upstream.url>/push`. The same rule applies to the App channel
  (§16).
- This is bark-server's native batch push endpoint; see its `docs/API_V2.md`.
  It exists since bark-server v2.1.9, the minimum supported version.
- bark-gate always sends `device_keys` as a JSON array, even for one key, so
  every push uses the batch path and the batch response format below.
- **One request**: the push endpoint targets one audience at a time, so it maps
  to one upstream request. Only the watchdog sends to several audiences at once;
  see §5 for the merge rule.
- **Basic auth**: if `upstream.user` and `upstream.password` are set, every
  request carries HTTP basic auth, for bark-servers run with `--user` and
  `--password`. A bark-server that rejects the credentials answers 418; that is
  a failed push like any other.
- **Timeout**: must be set, for example 10 seconds.
- **No retries**: a failed push returns 502, and the sender decides whether to
  resend. See §5 for watchdog retries.
- **Batch response** (verified against bark-server v2.4.0 source,
  `route_push.go`): the batch path always answers HTTP 200 with top-level
  `code` 200, even when some or all devices fail. Per-device results are in
  `data`:

  ```json
  {"code": 200, "message": "success", "timestamp": 1700000000,
   "data": [{"code": 200, "device_key": "EXAMPLEDEVICEKEY1"},
            {"code": 400, "device_key": "EXAMPLEDEVICEKEY2", "message": "failed to get device token: ..."}]}
  ```

  Request-level errors (bad JSON, too many keys for bark-server's
  `--max-batch-push-count`) return HTTP 400 with the same envelope and no
  `data`.
- **Success**: all of the following hold, otherwise the push failed:
  - HTTP status is 200;
  - the response is JSON with top-level `code` 200;
  - `data` is an array with exactly one entry per device key sent;
  - every entry has `code` 200.
- **Partial failure**: any entry with `code` other than 200, for example a
  device key that is unknown or whose token APNs rejected. bark-server has
  already delivered to the other keys. For a push request, v1 treats this as a
  full failure and returns 502; for watchdog alerts, see §5.
- The response echoes device keys and APNs error text. Never log or return any
  part of it.
- **Request content**: only `title`, `body`, `subtitle`, the fields in `set`, and
  `device_keys`. No other field appears.

## 7. Configuration

One YAML file, rendered by an external config generator. bark-gate itself never
generates, rotates, or stores any secret; it only reads this file.

- The file contains secrets; the docs must state its mode should be 0600.
  bark-gate warns, without failing, at startup and in `-check` when group or
  others can access the file.
- Error messages never print a name or key that fails validation, since it may
  be a misplaced secret (a device key pasted as an audience name, a token
  indented as a key).
- `upstream.url` has no credentials (they belong in `upstream.user` and
  `upstream.password`), query or fragment. `upstream.prefix` is one path
  segment of `A-Z a-z 0-9 - . _ ~`, not `.` or `..`.
- `upstream.prefix` and `upstream.password` differ from each other, from every
  token and from `app.key`: tokens and the app key are handed to senders and
  phones, so a reused value would be exposed with them.
- The file holds exactly one YAML document; a second one would be ignored
  silently, overrides and revocations included.
- Placeholders: every secret in this repository's docs and examples contains
  `EXAMPLE` and is public. bark-gate refuses to start, and `-check` fails,
  when a token, `app.key`, `upstream.password` or `upstream.prefix` contains
  it, naming the items but not the values.
- Config changes require a process restart; v1 has no hot reload.

```yaml
listen: 127.0.0.1:8090

upstream:
  url: http://127.0.0.1:8081
  prefix: EXAMPLEPREFIX          # optional; bark-server's url_prefix, without slashes
  timeout: 10s
  # user: EXAMPLEUSER            # optional; bark-server --user / --password
  # password: EXAMPLEPASSWORD0000

app:                             # optional; the App channel (§16)
  key: EXAMPLEAPPKEY0000000000000000000
  rate: 30/min                   # optional; this is the default

limits:                          # optional; these are the defaults
  title: 256
  subtitle: 256
  body: 3072

log:                             # optional
  level: info                    # optional; debug, info or warn; this is the default

watchdog:                        # optional
  state_file: /data/bark-gate/watchdog.json  # optional (§5)

audience_title_prefixes:         # optional (§4)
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

**Startup validation**: any failing item refuses startup. The error names the
item and the key, but never prints a secret value.

- Audience and principal names allow only `[a-z0-9-]`.
- An audience must not be empty; every audience a principal references must
  exist.
- Tokens:
  - Must not be empty and must not repeat across principals.
  - At least 22 characters (about 128 bits of entropy).
  - Generated randomly by the external generator, with at least 128 random bits.
  - Because a token cannot be brute-forced, bark-gate does not rate-limit
    authentication failures and makes no decisions by IP. The README must state
    this.
- `via` must be `header` or `url`.
- `set` keys must be in the allowlist, and `level` must be a valid value.
- `heartbeat.timeout` must be at least 1 minute; every audience in
  `heartbeat.notify` must exist.
- `upstream.user` and `upstream.password` are both set or both absent, and
  neither is empty when set. The password is a secret.
- `upstream.prefix` may be empty; when set it contains no slashes.
- `app.key`, when `app` is present (a bare `app:` counts as present): at
  least 22 characters from `A-Z a-z 0-9 - . _ ~`, so it needs no escaping in
  a URL path; generated randomly with at least 128 random bits; and different
  from every principal's token.
  `app.rate` follows the `rate` format (§8) and defaults to `30/min`.
- Each `limits` value must be a positive integer.
- `log.level` is `debug`, `info` or `warn`; absent means `info`. It cannot be
  `error`, which would hide warnings such as an exposed config file.
- `watchdog.state_file` is optional; empty or absent keeps watchdog state in
  memory only. Its directory must exist and be writable, and an existing
  file must be readable; `-check` checks this too (§5).
- Every file bark-gate writes at run time has its path, or its directory, set
  in the config; there are no fixed runtime paths.
- Unknown keys are an error, so typos are never silently ignored.

## 8. Rate limiting

- One token bucket per principal. `rate` is written like `30/min` or `5/s`;
  omitted means no limit.
- Over the limit returns 429.
- Heartbeat and push are counted separately: each principal has one bucket for
  pushes and one for heartbeats, both at the principal's `rate`. Heartbeats do
  not consume the push quota.
- State is kept only in memory. This is a deliberate simplification and must be
  stated in a code comment: in a multi-instance deployment each instance counts
  separately.

## 9. Security requirements

- Token comparison and lookup: see the authentication order in §4.
- Authentication and ACL failures have responses and timing as identical as
  possible; see the 404 rule in §4.
- Set server timeouts: `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`,
  `IdleTimeout`. Cap the request line and headers at 64 KiB (the largest
  legitimate request, a url-mode GET push, needs about 11 KiB).
- Every response carries `X-Content-Type-Options: nosniff`.
- Request bodies have a limit; see §4.
- Do not trust `X-Forwarded-For`. bark-gate makes no decision by IP; source IP
  restrictions belong to the reverse proxy in front.
- **Logging**
  - One JSON object per line, written to stderr, from `log.level` (§7) up.
    Access log records and watchdog state changes are INFO, except that a
    request answered 502 is WARN and has an `error` field: bark-gate's own
    description of the failure, such as `upstream: timeout` or
    `upstream: HTTP status 404`, never text from bark-server.
  - Record: time, principal name, audience name, method, path (without query),
    result status code, duration in milliseconds (`duration_ms`).
  - Log the path only for known routes (`/push/...`, `/heartbeat`,
    `/healthz`, and the App channel as below); log every other path as
    `<other>`. Old links keep calling bark-server's former routes, such as
    `/<device_key>/...`, with device keys in the path.
  - Never record: tokens, the query `k`, device keys, `upstream.prefix`, `upstream.password`, or push
    content.
  - On authentication failure the principal name is empty, and the attempted
    token is not recorded.
  - App channel requests (§16) log the path as `/app/<redacted>/ping` or
    `/app/<redacted>/register`, and every other App channel path as
    `/app/<redacted>/<redacted>`: such paths can hold device keys, as the
    app's own test push does. Never record `app.key`, the query (it holds
    `devicetoken` and `key`), or any part of bark-server's response.
- **Reverse proxy requirements.** bark-gate works behind any reverse proxy. The
  docs state product-neutral requirements, and give tested examples (Caddy and
  nginx at minimum) in `docs/reverse-proxy.md`, each with the version it was
  verified on. The requirements:
  - Route only `/push/`, `/heartbeat`, `/app/` and optionally `/healthz` to
    bark-gate. Route nothing to bark-server: its `/push`, legacy
    `/<device_key>/...` and `/mcp` endpoints all push without bark-gate.
  - Keep bark-server listening on loopback only.
  - Forward paths unchanged.
  - Log the path without the query. The query of a url-mode GET holds both the
    token and the push content, so removing only `k` is not enough.
  - Log every `/app/` path as a placeholder: the path itself carries the App
    channel key, and some paths add a device key after it.
  - Do not log the proxy's own 404s: old links keep calling bark-server's
    former routes, such as `/<device_key>/...`, with device keys in the path.
  - Scrub every log the proxy writes, not only the access log. Verified
    behavior (2026-11-30): Caddy 2.11.9 site-level log filters do not apply to
    `http.log.error`, which needs a filter on the default logger; nginx
    1.31.10 writes the full request line and upstream URL to `error_log` at
    level `error`, and cannot filter it.
  - Do not log `Authorization` (Caddy redacts it unless `log_credentials` is
    on), and do not add proxy basic auth on bark-gate paths, which would
    collide with the Bearer header.
  - Pass request lines and bodies up to 16 KiB (a url-mode GET push with every
    field at its limit has a URL of about 11 KiB), set the read timeout above
    `upstream.timeout`, and do not cache or retry push requests.
  - Restrict source addresses here if needed; bark-gate ignores
    `X-Forwarded-For`.

## 10. Out of scope

- bark-server endpoints beyond §6 and the App channel allowlist (§16); calling
  APNs directly, bypassing bark-server.
- Databases, an admin UI, an admin API; heartbeat state shared between
  instances; heartbeat history or a query interface.
- Config hot reload (SIGHUP).
- IP-based access control; rate limiting of authentication failures.
- Multi-level heartbeat alerts; retries for the push endpoint.
- A transition period for token rotation: after rotation the old token stops
  working immediately.
- Encrypted pushes (Bark's `ciphertext`).

## 11. Technology and releases

- Written in Go, using only the standard library, except for YAML parsing
  (`go.yaml.in/yaml/v3` is allowed). Builds into a single static binary, with a
  memory target of about 10 MB.
- Releases: GitHub Releases, for four platforms: `linux/amd64`, `linux/arm64`,
  `darwin/amd64`, `darwin/arm64`.
  - Assets are bare binaries, not archives, named `bark-gate_<os>_<arch>`, for
    example `bark-gate_linux_arm64`.
  - Tags are `v<version>`.
  - GitHub records a sha256 digest for each release asset automatically, so no
    separate checksum file is published.
  - CI signs a build provenance attestation for each asset before it publishes
    the release; `gh attestation verify` checks it.
  - With this, a generic release downloader can build the asset name from
    `{version}` and `{target}` and install it.
- CI runs `go vet`, `staticcheck`, `go test -race`, and cross-compiles all four
  platforms. A weekly run also fuzzes config loading and request handling.
- Flags: `bark-gate -config <path>`. Also `bark-gate -check -config <path>`:
  validates the config without starting the server; the exit code tells whether
  it passed.
- Version: `bark-gate -version`.

## 12. Test requirements

- **Config validation**: each rule in §7 has one case that is rejected.
- **Authentication**
  - A header token and a url token are rejected when swapped.
  - Both credentials at once, or neither, return 404.
  - A wrong token, an audience outside the grant, and a nonexistent audience all
    return 404 with byte-identical bodies.
  - A GET request in header mode is rejected.
- **Fields**
  - Fields outside the allowlist are dropped.
  - Fields in `set` override the sender's fields of the same name.
  - A sender cannot set `device_keys` through JSON or the query.
  - Over-long fields return 400.
  - A POST with the wrong Content-Type returns 415.
- **Upstream**: simulate bark-server with `httptest`.
  - Assert field by field that the request body bark-server receives is correct.
  - Upstream timeout, a 5xx response, HTTP 200 with a top-level `code` other
    than 200, a batch response where one or all entries fail, a `data` array of
    the wrong length, and a non-JSON body all make bark-gate return 502 without
    passing through upstream content.
  - The fake bark-server returns the verified batch format from §6.
- **Responses**: every response carries `Cache-Control: no-store`.
- **Heartbeat**: with an injectable clock, cover:
  - Exactly one push after a timeout;
  - One push after recovery;
  - On push failure the state is kept and the push is resent on the next check;
  - The grace period after a restart;
  - With a state file: lost survives a restart and recovers on the first
    heartbeat; queued alerts survive a restart; a corrupt file logs a warning
    and starts fresh; a removed principal is dropped; a missing or read-only
    directory and an unreadable file fail startup and `-check`, which leaves
    no file behind;
  - One log line per state change, without device keys;
  - Device key deduplication when sending to several audiences.
- **Rate limiting**: over the quota returns 429; heartbeat and push are counted
  separately.
- **Logging**: search the log output of every test case; no token, `k`, device
  key, or prefix may appear.
- **App channel** (§16):
  - `GET /ping` and `GET /register` are forwarded with the right path (with
    and without `upstream.prefix`) and the query unchanged; bark-server's
    status code and body come back unchanged.
  - Every other path or method, a wrong key, and a disabled App channel all
    return the same 404 as §4, headers included.
  - Over `app.rate` returns 429.
  - Pushes work with and without `upstream.prefix`.
  - `app.key` equal to a principal's token fails validation.
  - The log contains no `app.key`, `devicetoken`, device key or response body.

## 13. Documentation

- `README.md`: purpose, deployment (the diagram in §2), configuration (§7),
  interface (§4), reverse proxy requirements (§9) with a link to
  `docs/reverse-proxy.md`, deployment notes (no TLS on trusted networks only,
  Docker networking, single instance with heartbeats, minimum bark-server
  version), and the security model.
- The **security model** must state clearly what bark-gate protects against and
  what it does not:
  - A sender is compromised: only its own token leaks. The attacker can push only
    within its policy, that is, the granted audiences, the forced fields, and the
    rate limit. Replacing that one token stops it.
  - The machine running bark-gate or bark-server is compromised: everything is
    lost. bark-server's database stores device tokens, and the APNs private key
    is public in bark-server's source code, so an attacker can push directly,
    bypassing bark-gate.
  - With url tokens, link previews may trigger pushes by accident; see §4.
  - A reverse proxy that routes anything to bark-server bypasses bark-gate
    entirely; see §9.
  - Anyone with `app.key` can register devices and receive a device key. Their
    devices still get no pushes from bark-gate, because only configured
    audiences receive pushes. A leaked `app.key` is replaced in the config and
    in the server address on every phone; `app.rate` limits how fast
    bark-server's database can be filled.
  - Device keys must stay secret from everyone, not only senders: registering
    with an existing device key and a new device token replaces the binding.
    Anyone with `app.key` and a configured device key can redirect that
    phone's pushes to their own device, or disable them by registering the
    token `deleted`. bark-gate cannot tell this apart from the phone's own
    re-registration, which the app sends on every launch, and does not try.
  - Rate limits and heartbeat state are per process.
  - A leaked heartbeat token lets its holder keep a dead host "alive", so no
    loss alert is sent.
  - A holder of `app.key` can use up `app.rate` and block registrations.
  - Docker's published ports bypass host firewalls; bark-server's port must
    not be published.
- `README.md` for the App channel (§16):
  - the server address to enter in the Bark app;
  - migration that keeps existing device keys (§16);
  - the app features that stop working, and what to use instead;
  - removing unused servers from the app, including the default
    `https://api.day.app`, so fewer copies of the device token exist.
- `AGENTS.md`: the public repository rule in §0, build and test commands, and the
  design constraints in this document.

## 14. Left to the implementation

- For url-mode GET pushes: decode non-ASCII query parameters (such as Chinese) as
  UTF-8, and decide whether `+` means a space. Decided: match the default
  behavior of `net/url` (`+` is a space, a literal plus is `%2B`), documented
  in the README.

## 15. Open questions

None at present.

## 16. App channel (v0.2)

v0.1 forwarded only pushes and heartbeats, so the Bark app had to reach
bark-server directly, through a reverse proxy route guarded only by
`url_prefix`. That route bypassed every bark-gate ACL: anyone with the prefix
and a device key could push. The App channel forwards the few requests the app
needs, so bark-gate becomes the only way into bark-server.

### What the app sends

Verified against the Bark iOS source (`Common/Moya/BarkApi.swift`,
`Common/Moya/BarkTargetType.swift`, `Controller/ServerListViewModel.swift`,
`Controller/NewServerViewModel.swift`, `Common/ServerManager.swift`; commit
`a5c1cf5`, 2026-11-13) and bark-server (`route_register.go`; commit `a365aa9`,
2026-11-06):

- The app builds each URL by appending the path to the server address the user
  entered, so an address with a path, such as `https://push.example.com/app/<key>`,
  works.
- Only two requests, both `GET` with URL-encoded query parameters:
  - `GET /ping` when a server is added and when the server list is checked.
  - `GET /register?devicetoken=<token>&device_type=ios|watchos[&key=<device_key>]`
    at every launch for every server, and when a key is reset. Resetting a key
    or deleting a server first sends `devicetoken=deleted` for the old key.
  - The app reads the device key from the response field `data.key`.
- bark-server's `GET /register` reads the query; registering an existing key
  with a new token replaces the binding.
- The app also sends pushes itself: the home screen test push, the Shortcuts
  push actions, and the Apple Watch test push. They use bark-server's native
  push routes (`/<device_key>/...`, `/push`), which the App channel does not
  forward. Use a url-token principal (§3) for such pushes.

### Interface

```text
GET /app/<app_key>/ping
GET /app/<app_key>/register?<query>
```

- The server address entered in the app is `https://<host>/app/<app_key>`,
  without a trailing slash.
- Order:
  1. **Key.** `app_key` is compared in constant time, as tokens are (§4).
  2. **Allowlist.** Only `GET` with the path `ping` or `register`, exactly.
  3. **Rate.** One global token bucket for all App channel requests, at
     `app.rate`; over the limit returns 429.
  4. **Forward.**
- A disabled App channel (no `app` in the config), a wrong key, and anything
  outside the allowlist (other paths such as `push`, `register/<key>`,
  `healthz`, `info` or `/<device_key>/...`, other methods, extra path
  segments) all return the same 404 as §4.
- **Forwarding**: `GET <upstream.url>[/<upstream.prefix>]/<path>?<query>`, with
  the query unchanged and the same basic auth and timeout as pushes (§6). No
  client header and no request body is forwarded.
- **Response**: bark-server's status code, `Content-Type` and body, unchanged,
  because the app needs the device key from the body. `Cache-Control: no-store`
  is still set. The body is capped at 1 MiB. An upstream timeout, connection
  error, an over-long body or a status outside 200–599 returns an empty 502.
- This is the only place where bark-server's response reaches a client. It is
  still never logged (§9).

### Migration that keeps device keys

Device keys stay the same as long as bark-server's database is kept, so
bark-gate's audiences need no change and pushes continue during the switch.

1. Add `app` to the bark-gate config, keep `upstream.prefix` equal to
   bark-server's current `url_prefix`, and restart bark-gate.
2. Switch the reverse proxy: route `/app/` to bark-gate, and remove every route
   to bark-server.
3. Only then, on each phone: add the new server
   `https://<host>/app/<app_key>`, use "Reset Key" on it to enter the phone's
   existing device key, then delete the old server.

Deleting the old server makes the app send `devicetoken=deleted` for the old
key to the old address. After step 2 that address returns 404, so nothing
happens. **Never delete the old server before step 2**: bark-server would
receive `deleted` and the device key would stop working.
