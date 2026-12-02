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
| `internal/watchdog` | Heartbeat state machine, its log lines and its state file; sends alerts through `push.Sender` (§5) |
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

### Package APIs

The existing packages follow these conventions; new APIs follow them too.

- **Small surface.** Export only what another package calls. Fields of
  stateful types are unexported; a caller that needs a fact gets a method.
  Every exported identifier has a doc comment.
- **One constructor.** A type with invariants or state is built by `New`
  (or `NewX` when the package has several types), never as a struct literal
  at the call site. It returns an error only if its input can be invalid,
  and it validates everything it is given.
- **Parameters.** Required dependencies are positional. Optional settings, or
  a long list of settings, go in one `Options` struct whose zero values are
  safe defaults (a nil `*slog.Logger` discards).
- **Accept interfaces, return concrete types.** Constructors return a
  concrete pointer for stateful types; small values (`Rate`, `Set`,
  `Message`) are passed by value.
- **Errors.** Wrap with `%w`. A condition callers act on is a sentinel error
  in the owning package (`push.ErrPartial`) and is matched with `errors.Is`.
  A lookup that must not say why it failed returns `ok bool`, not an error.
  No error text carries a secret.
- **Concurrency.** A type that is safe for concurrent use says so in its doc
  comment; one that is not says which methods must not overlap.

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

### Model integrity — mandatory

The same failures keep coming back: a rule decided again by each caller, two
independent facts carried by one flag, derived data written into authored
data, and a new kind of thing that one consumer forgets. These rules prevent
them. A change that cannot keep a rule stops and says so rather than adding a
special case.

- **One source of truth.** What the operator writes in the config is the
  truth. Everything that can be computed from it is computed, never written a
  second time.
- **One owner per fact.** A fact is computed by one function or method in the
  package that owns it. Callers never rebuild it from a local copy, closure or
  loop. If two packages need it, it moves down to its owner; a caller that
  needs a variant gives the owner a parameter.
- **Kinds go behind an abstraction.** When several kinds share a behavior,
  the owning package defines one interface and one registry of its
  implementations. Generic code iterates the registry; it never switches on
  the kind or reads each kind's own fields. Adding a kind is one
  implementation plus one registry entry, so a forgotten case fails to build
  or fails a test.
- **Authored data stays authored.** Types that hold what the operator wrote
  hold only that, plus parse bookkeeping. Nothing writes into them after
  loading. Derived facts live in derived values and are read through them.
- **Every reference is declared once.** A field that names another object
  (for example an audience in an ACL or in `notify`) is a reference kind.
  Resolving and validating it go through that one declaration, which also
  knows where the reference sits in the config. A new reference kind ships
  with a test.
- **One property per flag.** A declaration that would answer two independent
  questions is split before the second meaning is added.
- **One shape per concept.** Wherever a concept is exposed (an API, a log
  record, `-check` output), it has one type. A new accessor for a concept that
  already exists returns the existing type.
- **One kind of thing per collection.** A collection never mixes kinds that
  callers must tell apart by field values; each kind gets its own type and
  collection.
- **Validation reports; it does not re-derive.** Checking reads resolved and
  derived results and reports problems. It does not parse or compute a second
  time. One function owns "what is wrong with this input", and every command
  that refuses bad input (startup and `-check`) calls it.

### Patterns

Each pattern is introduced only once a second kind or a second caller exists;
with one, a plain function is enough.

- *Pipeline of immutable stages.* Load the config, resolve references once,
  derive values, assemble dependencies, run. Each stage reads the previous
  stage's result and returns a new value; no stage edits what an earlier
  stage returned. A stage that needs a modified copy asks the type's owner for
  one deep copy, never copies parts by hand.
- *Strategy with a registry*, for behavior that varies by kind: one interface
  in the owning package, one file per implementation, one registry that is
  the only list of them.
- *Adapter*, for several ways of writing one fact: each form becomes the same
  record through one constructor, and nothing downstream sees which form it
  was.
- *Read model with query methods.* A derived value answers questions through
  methods. A caller with a new question adds a method; it does not scan the
  value's collections itself.
- *Value objects with one constructor.* Small values compare by value. A
  value with invariants is built by one constructor, never assembled field by
  field at call sites.
- *Single source for side effects.* Writing a file or a record goes through
  one function per effect that owns its safety (atomic replacement, no
  overwrite, permissions); nothing else writes that kind of thing directly.

## Changing code

- **Look before writing — mandatory.** Before writing a helper or a loop,
  search the Go standard library first (`slices`, `maps`, `strings`, `cmp`,
  `os.CopyFS` …), then this repository, then `gopkg.in/yaml.v3`, and use what
  exists. A hand-written version of something one of them already has is not
  written, even once. A helper two packages need lives once, in the lowest
  package that owns its concern.
- **Lock behavior before moving code.** Write characterization tests against
  the current code, in a commit of their own, and keep them unchanged through
  the refactor.
- **Golden files change only on purpose.** An update is explicit, and its
  commit says why each changed file changed. A golden file nothing produces
  any more is an error. Golden files contain invented data only.
- **Functions stay short.** A function is at most 60 lines, unless it is one
  flat table. Guard: `internal/boundary` checks non-test files. Longer work is split into named steps that each do one thing.
- **Formats change in place.** Before 1.0, config and other formats change in
  place: the release notes and README say what changed, and no compatibility
  shim keeps the old form working.
- **Runtime paths are configured.** Everything an operator may need to
  change is a config key. Every file bark-gate writes at run time, temporary
  files included, takes its path or directory from the config; never a fixed
  path or the working directory by default.
- **Scope.** Keep changes scoped; add focused tests with invented data for
  changed behavior; update examples and their tests when formats change.
- Run `go vet ./...`, `gofmt -l .` and `go test -race ./...` before every
  commit.

## Guards and known violations

- **Guard what can be checked.** A rule a test can enforce (which packages may
  import which, which names may appear where, which fields a type may hold,
  how long a function may be) gets that test. Prose alone is for what no test
  can see.
- **Guards only get stricter.** Code moves to satisfy a guard; the guard is
  never loosened to let code pass. A guard over existing debt keeps an
  allowlist that may only shrink.
- **Name guards where they exist.** A rule says which test guards it; a rule
  without a guard says nothing, and a missing guard is not permission.
  Existing guards: `internal/boundary` (dependency direction, no `net/http`
  in domain packages, function length), the `go.mod` test (dependencies),
  `barktest`'s capturing logger (no secrets in output).
- **Known violations are listed, not copied.** Code that predates a rule is
  listed below. Do not copy or extend it. Remove each line in the change that
  fixes it.

### Known violations

None.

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

## Token economy

Every token read or written costs the same budget as the work. Spend it on the
task.

- **Find, then read.** Locate code with a search, then read only the lines the
  change needs. Read a whole file only when the change touches most of it.
- **Read once.** Do not read a file again that is already in context, nor
  after editing it: a failed edit reports itself.
- **Keep command output short.** Filter, count or tail long output. Quote only
  the line of an error that decides the fix.
- **Batch.** Independent tool calls go together in one step.
- **Delegate wide searches.** When an answer needs many files but only the
  conclusion, hand the search to a subagent where one exists, and keep only
  its summary.
- **Answer first.** Start with the result. No preamble, no repeating the
  request, no narrating tool calls, no pasting code that was just written or
  did not change; cite paths and lines instead. Explanation the user asks for
  is given in full.
- **Stop when done.** No unrequested extras or lists of alternatives. Name a
  follow-up in one line.
