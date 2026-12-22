# Development rules

The project rules of [AGENTS.md](../AGENTS.md), kept here so that file stays
within the size agents read. They are mandatory in the same way.

## Language — project specifics

Extends the baseline "Language" section of AGENTS.md. Non-English text appears only
where required, such as string literals in tests for non-English input (for
example, UTF-8 query decoding, spec §14).

## Spec and scope

- [docs/spec.md](spec.md) is the specification. Behavior follows it;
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
| `internal/config` | Strict YAML parsing and spec §7 validation; builds the domain packages' values directly. It knows every section, because strict decoding and the checks across sections (reused secrets, unknown audiences) need the whole file |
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

### Model integrity and patterns — project specifics

Extends the baseline "Model integrity" and "Patterns" sections of AGENTS.md.

- **One source of truth.** The authored data is what the operator writes in
  the config.
- **Every reference is declared once.** An audience in an ACL or in `notify`
  is a reference kind. The declaration knows where the reference sits in the
  config. A new reference kind ships with a test.
- **One shape per concept.** This includes log records and `-check` output.
- **Validation reports.** Startup and `-check` call the same function.
- *Pipeline of immutable stages.* Load the config, resolve references once,
  derive values, assemble dependencies, run.

## Project facts

- **Storage policy.** The only persistent state is the optional watchdog state
  file, and its only home is the path the operator sets in
  `watchdog.state_file`; without it, state is in memory. bark-gate runs on
  hosts it does not know, so it cannot name the partition and disk: the README
  tells the operator to choose a path on persistent storage, not on the
  operating-system disk, and to record its path, partition and disk. The
  temporary file used for atomic replacement sits in the same directory.
  bark-gate makes no backups. The example path `/data/bark-gate/` stands for
  such storage.
- **Modules.** See "Packages" and "Dependency direction".
- **Files.** `cmd/bark-gate` reads the config file; `internal/watchdog` reads
  and writes the state file. Nothing else touches a file.
- **Ownership table.** The table in "No duplicated logic".
- **Logging.** The abstraction is `*slog.Logger`; `newLogger` in
  `cmd/bark-gate/main.go` alone binds it to a backend. The level comes from
  `log.level`, which stops at `warn`, so no setting can hide a warning such as
  an exposed config file. Format and destination are not configurable: spec §9 fixes one
  JSON object per line on standard error, and the service manager routes it.
  `ERROR`: bark-gate stops. `WARN`: something needs the operator. `INFO`:
  requests, state changes, start and stop. `DEBUG`: failures that need no
  action.
- **Fixed limits.** Limits that protect bark-gate (token length, request
  sizes, server timeouts, upstream response size) and the idle connection pool
  are named constants whose comment says why. They are not config keys: the
  protective ones must not be weakened by a setting, and the pool size is
  internal tuning.

## Changing code — Go specifics

Extends the baseline "Changing code" section of AGENTS.md with this project's
instantiation of each generic rule.

- **Look before writing.** Go standard library first (`slices`, `maps`,
  `strings`, `cmp`, `os.CopyFS` …), then this repository, then
  `go.yaml.in/yaml/v3`.
- **Golden files change only on purpose.** An update is explicit, and its
  commit says why each changed file changed. A golden file nothing produces
  any more is an error. Golden files contain invented data only.
- **Functions stay short.** At most 60 lines, unless it is one flat table.
  Guard: `internal/boundary` checks non-test files.
- **Formats change in place.** Before 1.0, config and other formats change in
  place: the release notes and README say what changed, and no compatibility
  shim keeps the old form working.
- **Runtime paths are configured.** Everything an operator may need to
  change is a config key. Every file bark-gate writes at run time, temporary
  files included, takes its path or directory from the config; never a fixed
  path or the working directory by default.
- Run `go vet ./...`, `gofmt -l .` and `go test -race ./...` before every
  commit.

## Guards — project specifics

Extends the baseline "Guards and known violations" section of AGENTS.md.

- **Existing guards.** `barktest`'s capturing logger (no secrets in output),
  and in `internal/boundary`:

  | Guard | Checks |
  | --- | --- |
  | `TestDependencyDirection` | The import table; no `net/http` in domain packages |
  | `TestModuleDependencies` | `go.mod` requires only `go.yaml.in/yaml/v3` |
  | `TestFunctionLength` | At most 60 lines |
  | `TestSideEffects` | File writes, processes, direct output and the log backend stay with their owners |
  | `TestNoHostPaths` | No host path in source |
  | `TestNoCopies` | No function body or struct shape in two packages |
  | `TestEnglish` | No other script outside string literals in tests |
  | `TestAgentsFileSize` | `AGENTS.md` is at most 32 KiB |
  | `TestGuardsAreNamed` | This table names exactly the guards that exist |
  | `TestTablesMatch` | The import table and the ownership table match the code |

- **Rules without a guard**, kept by review: one owner per fact, one shape per
  concept, settling the model first, constant log messages and errors handled
  once (they need judgment about meaning); constant-time lookup (timing cannot
  be tested reliably); scope of action and storage on the operator's host
  (outside the repository).

### Known violations

None.

## Build, test and release

```bash
go vet ./...
go test -race ./...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/bark-gate_linux_arm64 ./cmd/bark-gate
```

- Supported targets: `linux/amd64`, `linux/arm64`, `darwin/amd64`,
  `darwin/arm64`. CI runs vet, staticcheck, race tests and all four
  cross-compiles, starts `examples/bark-gate.service`, and fuzzes weekly.
  Commit the input of a fuzz failure under `testdata/fuzz` with its fix, after
  checking that it is synthetic.
- Release assets are bare binaries named `bark-gate_<os>_<arch>`; tags are
  `v<version>`. Downstream tools download by this format, so never change it.
- A `v*` tag publishes a release with write access, so the repository must
  protect `v*` tags with a ruleset that lets only maintainers create them.
  Actions in workflows are pinned to commit SHAs; Dependabot proposes updates.
- Security reports go through GitHub private vulnerability reporting; see
  [SECURITY.md](../SECURITY.md).

## Documentation and validation

- Config format changes update the README, the example config and the example
  config's load test together.
- Reverse proxy examples in [docs/reverse-proxy.md](reverse-proxy.md)
  are security-relevant. Change one only after testing it as that page
  describes, and update its tested version and date.
- Add focused synthetic tests for changed behavior. Tests use `httptest` for
  bark-server; no real networks, credentials or deployments.
- Do not install or deploy anything to test a change.
