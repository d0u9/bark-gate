# AGENTS.md

## Public repository — privacy is mandatory

**This repository is public. Anyone can access, copy and retain its contents
and Git history. Never put user data, private data or deployment-specific data
in this repository, even temporarily or in an untracked or ignored file.**

- This applies to code, comments, docs, examples, tests, fixtures, snapshots,
  logs, screenshots, generated files, commit messages and PR descriptions.
- Never include real device keys, tokens, `url_prefix` values, credentials,
  hostnames, domains, addresses, people's names, account identifiers or local
  user paths. Encryption, redacting only the secret, and `.gitignore` do not
  make real data suitable for this repository.
- Use wholly synthetic values:
  - names and hosts: `alice`, `bob`, `host-a`;
  - domains: `example.com`, `example.net`, `example.org`, `.test`;
  - addresses: `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`,
    `2001:db8::/32`;
  - device keys, tokens and prefixes: obvious placeholders such as
    `EXAMPLEDEVICEKEY1`, `EXAMPLETOKENHEADER0000000000000000`, `EXAMPLEPREFIX`.
- The only real identifiers allowed are the repository's own path
  (`github.com/d0u9/bark-gate`, used in links and the Go module path), the
  LICENSE copyright line, and public upstream projects such as bark-server.
- Do not read private repositories or local private configuration to find
  reference values. Reproduce bugs with invented data.
- Check changes for private data before staging. Never bypass hooks
  (`--no-verify`) or disguise a rejected value.
- If real data seems necessary, stop and ask the maintainer for a synthetic
  alternative. If private data is found, stop propagating it and report it
  without quoting it. Deleting it in a later commit does not undo disclosure.

## No concrete deployments — mandatory

**bark-gate is a general gateway. It does not know who uses it or where it is
deployed.** Never add a real host, sender, audience, reverse proxy route or
deployment definition to this repository. Deployment definitions live in the
user's own private configuration. `examples/` and tests are the only places
with sample deployments, and both stay synthetic.

## Language

English is the project language. Identifiers, comments, docs, commit messages,
log messages and error messages are all in English. Other languages appear
only where required, such as string literals in tests for non-English input
(for example, UTF-8 query decoding, spec §14).

## Spec and scope

- [docs/spec.md](docs/spec.md) is the specification. Behavior follows it;
  §4–§8 and §16 are normative, §9 and §12 are acceptance criteria.
- Do not add anything listed in spec §10 (out of scope), and do not add
  features the spec does not ask for. Spec §15 lists open questions; do not
  implement them until the maintainer decides.
- `group` means only Bark's notification grouping field. Recipients are always
  called audiences.
- When the spec is unclear, ask the maintainer. Record confirmed decisions in
  the README or the spec; leave undecided parts open.

## Design

High cohesion, low coupling. Each package owns one concern and talks to others
through small, well-named APIs, never through their internals. One concern
lives in one place; a rule is defined once and every caller reuses it.

### Packages

| Package | Owns |
| --- | --- |
| `cmd/bark-gate` | Wiring only: flags, `-check`, `-version`, the watchdog loop, signals, assembling dependencies |
| `internal/config` | Strict YAML parsing and spec §7 validation; builds the domain packages' values directly |
| `internal/access` | Principals, token and App channel key lookup, `via`, ACL, audience key resolution and deduplication; returns one opaque denial (§4, §16) |
| `internal/push` | `Message`, the `Sender` interface, field allowlist, length limits, `set` merge, `level` rules (§4) |
| `internal/ratelimit` | Token buckets and `rate` parsing (§8) |
| `internal/watchdog` | Heartbeat state machine; sends alerts through `push.Sender` (§5) |
| `internal/upstream` | bark-server client: implements `push.Sender` with the §6 success rules, and forwards App channel requests (§16) |
| `internal/server` | HTTP: routing, 405/413/415, request decoding, the App channel allowlist, the 404 response, access log (§4, §9, §16) |
| `internal/barktest` | Test doubles only: the fake bark-server, a recording `push.Sender`, and the capturing logger |

New code goes into the package that owns its concern. If no package owns it,
ask before adding one.

### Dependency direction

Dependencies point toward the domain, never back toward callers.

| Package | May import (internal) |
| --- | --- |
| `push`, `ratelimit` | nothing |
| `access`, `watchdog`, `upstream` | `push` |
| `server` | `access`, `push`, `ratelimit`, `watchdog` |
| `config` | `access`, `push`, `ratelimit`, `watchdog` |
| `barktest` | `push` |
| `cmd/bark-gate` | anything |

Only `_test.go` files may import `barktest`, from any package.

- Domain packages (`push`, `access`, `ratelimit`, `watchdog`) import no
  `net/http` and no configuration code. They take plain values.
- `config` builds domain values directly; there are no parallel config-only
  copies of domain types.
- The watchdog does not know audiences. Its notify device keys are resolved
  and deduplicated once at startup by `access` and passed in as plain values.
- A boundary test (`internal/boundary`) parses every package's imports with
  `go/parser` and checks them against this table, including that domain
  packages import no `net/http`. Change the table and the
  test together, in the same commit, and only with the maintainer's approval.

### Abstraction

- Test doubles live once, in `barktest`. Do not write another fake
  bark-server, fake sender or capturing logger in a test file.
- Use an interface at I/O boundaries and wherever a concept has more than one
  implementation. In v1 that is `push.Sender`: implemented by `upstream` and
  by test fakes, used by `server` and `watchdog`. App channel forwarding is
  an interface defined in `server`, its only consumer, and implemented by
  `upstream`; `server` still does not import `upstream`.
- An interface with one consumer is defined in that consumer. An interface
  with several consumers is defined once, in the domain package that owns the
  concept (`push.Sender` lives in `push`). Never declare the same interface
  twice.
- Pure logic uses concrete types with plain-value APIs. Tests use the real
  implementation; do not add an interface only to fake pure logic.
- Time is a parameter, not a dependency: `Allow(now)`, `Beat(name, now)`,
  `Check(now)`. Domain packages never read the wall clock. `cmd/bark-gate`
  gives `server` a `now func() time.Time` and runs the watchdog ticker. Tests
  pass explicit times; there is no fake clock or fake ticker.

### No duplicated logic

- Before writing a function, search the repository for one that already does
  the job, and reuse or extend it. If the same logic would appear in a second
  place, extract it into its owning package instead of copying it.
- Shared paths in this project, each implemented exactly once:

  | Logic | Used by | Lives in |
  | --- | --- | --- |
  | Credential extraction (Bearer header or `k`; both or neither is a denial) | push, heartbeat | `server` |
  | Constant-time secret lookup | tokens, `app.key` | `access` |
  | Principal lookup, `via` check, ACL | push, heartbeat | `access` |
  | Method rules per `via` | push, heartbeat | `server` |
  | The 404 response | every denial | `server` |
  | Building and sending the upstream request, and the upstream URL with or without `prefix` | push, watchdog, App channel | `upstream` |
  | `set` merge and `level` rules | push, watchdog | `push` |
  | Audience key merge and deduplication | push, watchdog | `access` |

- Review your own diff for duplication before committing.

### Tests and refactoring

- Guard mechanically checkable rules with tests, not prose alone.
- Before moving code, lock its behavior with tests and keep those tests
  unchanged through the refactor.

## Security invariants — mandatory

These restate the spec rules that are easiest to break silently while working
on something else. The spec is authoritative; if this section and the spec
disagree, follow the spec and report the difference.

**Never delete, skip or loosen a test that guards an invariant to make a change
pass. If a change seems to require it, stop and ask the maintainer.**

1. **Authenticate first** (§4, §16). Credential, principal, `via` and ACL
   checks all complete before 405, 413, 415, 429 or any body read. On the App
   channel, the key check completes before the allowlist and 429.
   - Guard: an unauthenticated GET to a header-only endpoint returns 404, not
     405; an unauthenticated request for an unknown audience and for a known
     one return the same 404; on the App channel, a wrong key returns the same
     404 for an allowlisted and a non-allowlisted path.
   - Pitfall: `ServeMux` method patterns (`"POST /push/{audience}"`) answer 405
     before the handler runs. Register path-only patterns and check the method
     after authentication.
2. **One denial** (§4, §16). Every authentication and ACL failure, and every
   App channel request outside the allowlist or with a wrong key or with the
   channel disabled, goes through one code path and produces the same status,
   headers and empty body. `access`
   returns a denial with no reason, so callers cannot leak one.
   - Guard: a table test over every denial cause compares the full response,
     headers included.
   - Pitfalls: `http.Error` sets `Content-Type` and `X-Content-Type-Options`,
     and `ServeMux`'s default 404 has the body `404 page not found`. Neither
     may be used for a denial.
3. **Constant-time lookup** (§4, §16). Compare the presented token (or
   App channel key) with every stored one using `crypto/subtle` and decide
   only after all comparisons, or look up its sha256 digest. Never use a raw token as
   a map key, and never return early on a match.
   - Guard: timing cannot be unit-tested reliably; `access` has a single exit
     for denials, and reviews check for early returns.
4. **No secrets in output** (§7, §9). Logs, error messages and `-check` output
   never contain a token, the query `k`, a device key, `upstream.prefix`,
   `upstream.password`, `app.key`, a device token or push content. Log the
   request path without its query, and App channel paths as
   `/app/<redacted>/<path>`.
   - Guard: every test logs through one capturing logger that fails the test if
     any fixture secret appears, including on upstream timeout and connection
     errors.
   - Pitfalls: `net/http` client errors include the full request URL, which
     contains `upstream.prefix`; never log or return them unsanitized.
     yaml.v3 type errors can quote the offending value; config errors are
     rebuilt as "item and key", never passed through.
5. **Opaque upstream** (§4, §6, §16). For pushes and heartbeats the client
   gets `{"ok":true}`, 204 or an empty 502; no upstream body, status text or
   error reaches the client. The App channel is the only exception: for
   `GET /ping` and `GET /register` it returns bark-server's status code,
   `Content-Type` and body unchanged, because the app needs the device key.
   No upstream body or error ever reaches the log, App channel included.
   - Guard: the fake bark-server returns a marker string; tests assert it
     appears in no push or heartbeat response and in no log line, and that
     App channel responses carry it unchanged.
6. **Exact upstream request** (§6). The upstream body holds only `device_keys`,
   `title`, `body`, `subtitle` and the policy's `set` fields.
   - Guard: the fake bark-server asserts the exact key set and values.
7. **Hardened server** (§4, §9). `ReadHeaderTimeout`, `ReadTimeout`,
   `WriteTimeout` and `IdleTimeout` are set; headers are capped at 64 KiB and
   the body at 16 KiB; no decision uses the client IP or `X-Forwarded-For`;
   every response carries `Cache-Control: no-store` and
   `X-Content-Type-Options: nosniff`. The only exceptions are the bodiless
   responses net/http writes before any handler runs (400 for a malformed
   request, 431 for oversized headers, `OPTIONS *`).
8. **Dependencies** (§11). Only the standard library, plus `gopkg.in/yaml.v3`.
   - Guard: a test fails if `go.mod` requires any other module.

## Build, test and release

```bash
go vet ./...
go test -race ./...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/bark-gate_linux_arm64 ./cmd/bark-gate
```

- Supported targets: `linux/amd64`, `linux/arm64`, `darwin/amd64`,
  `darwin/arm64`. CI runs vet, race tests and all four cross-compiles.
- Release assets are bare binaries named `bark-gate_<os>_<arch>`; tags are
  `v<version>`. Downstream tools download by this format, so never change it.
- A `v*` tag publishes a release with write access, so the repository must
  protect `v*` tags with a ruleset that lets only maintainers create them.
  Actions in workflows are pinned to commit SHAs.
- Security reports go through GitHub private vulnerability reporting; see
  [SECURITY.md](SECURITY.md).

## Documentation and validation

- Config format changes update the README, the example config and the example
  config's load test together.
- Reverse proxy examples in [docs/reverse-proxy.md](docs/reverse-proxy.md)
  are security-relevant. Change one only after testing it as that page
  describes, and update its tested version and date.
- Add focused synthetic tests for changed behavior. Tests use `httptest` for
  bark-server; no real networks, credentials or deployments.
- Do not install or deploy anything to test a change.
