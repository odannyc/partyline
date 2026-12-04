---
inclusion: fileMatch
fileMatchPattern: "**/*.go"
---

# Go conventions for Party Line

Follow [Effective Go](https://go.dev/doc/effective_go), the
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments), and the rules below. Where
this file and the existing code disagree, match the existing code and say so.

## Layout and layering

- The backend is an onion. Dependencies point inward:
  `cmd/server` (composition root) → `server` (HTTP and WebSocket) → `partyline/services` →
  `partyline/models`. `partyline/store` is an interface owned by the inner layers; the
  Postgres driver implements it.
- Only `config/` reads the environment. Everything else gets values through constructors.
  Never call `os.Getenv` outside `config/`. No environment-specific defaults in code.
- Wire dependencies in `cmd/server`. Pass them in through constructors and functional options
  (`WithX(...)`). No package-level mutable state and no `init()` side effects.
- Declare small interfaces where they are used (consumer side), not next to the
  implementation. Accept interfaces, return concrete types.
- `partyline/architecture_test.go` enforces the import rules. Keep it passing.

## Code

- `gofmt` and `goimports` (local prefix `github.com/odannyc/partyline`) on every file.
- `context.Context` is the first parameter of anything that does I/O or may block.
- Errors:
  - Return errors; don't panic for expected failures.
  - Wrap with `fmt.Errorf("pkg: what failed: %w", err)` so callers can use `errors.Is` and
    `errors.As`.
  - Services expose sentinel errors (`ErrLineBusy`, `ErrInvalidHouseKey`, ...). Handlers in
    `server/` map them to HTTP status codes in one `switch`. Don't leak internal error text to
    clients.
  - Don't log and return the same error; do one or the other.
- Validate input at the trust boundary (handlers, WebSocket messages) and again in the service
  for domain rules. Normalize with the helpers in `partyline/models` before validating.
- Secrets: store only hashes (bcrypt for house keys, SHA-256 for session tokens). Never log a
  key, token, or full connection string.
- Database access goes through sqlc. Edit `partyline/store/postgres/queries/*.sql`, then run
  `sqlc generate` (v1.30.0). Never hand-edit `sqlcgen/`. Schema changes are new numbered files
  in `migrations/` with both `up` and `down`.
- Keep goroutines owned: anything started must stop on context cancel or `Close`. Guard shared
  maps with a mutex and keep the critical section small.
- Names: short, clear, no stutter (`services.NewCallService`, not `services.NewCallServiceService`).
  Doc comments on exported identifiers start with the identifier's name.

## Tests

- Table-driven tests with `t.Run` subtests and readable `name` fields. Use the in-memory fakes
  in each package's tests instead of mocks.
- Property-based tests use `pgregory.net/rapid`. Name them `TestProp_<Name>` and say in the
  comment which design property (`.kiro/specs/party-line/design.md`, "Correctness Properties")
  and requirements they check. Use `t.Repeat` for state machines.
- Fix bugs test-first: write the failing test, watch it fail, then fix.
- `integrationtests/` drives only the public HTTP and WebSocket surface and is behind the
  `docker` build tag.
- Before you say a change is done, run:
  `go build ./...`, `go vet ./...`, `go vet -tags docker ./...`, `go test ./...`, and
  `gofmt -l` (must print nothing).
