# Conventions

Rules `gofmt`/`go vet` do NOT enforce — don't duplicate what tooling already catches.

## Error Handling

- Use `dherr.Error` (via `dherr.New`/`NewAuth`) for all domain errors. Never return a bare `errors.New`/`fmt.Errorf` from domain modules where a stable `Code` matters.
- Wrap unknown/external errors with `dherr.WrapAuth(err, context)` at authentication boundaries; use `dherr.New` for other domains.
- **Silent swallowing is forbidden.** If a non-critical operation handles an error, it must log it via `internal/logger` and push a notification payload to the collector — never discard silently. (Go's `_ =` discard on a domain error is a smell; see the telegram credential read for the correct pattern.)

### Patterns

Three shapes are in use. Pick the one that matches the orchestrator's treatment of the step:

| Pattern | When to use | Modules |
|---------|------------|---------|
| **Return error** | Downstream work cannot proceed without the value. The orchestrator collects the error into a notification and branches. | `auth.go` (login, initSession, RSA fetch), `account.go` (balance/round fetch) → surfaced via `Client.Login` / `Client.CheckDeposit` |
| **Return outcome** | Failure must not abort the workflow, but the caller wants a result. The function handles errors internally, pushes its own notification, then returns a value (never an error). | `buy.go`, `pension_reserve.go` (`int`: KRW spent this run, 0 when nothing was bought), `charge.go` (`bool` canPurchase) |
| **Return ok flag** | Failure must not abort the workflow, but the caller must tell it from "nothing to report". The function logs the failure and returns `ok=false`; the settlement then shows `조회 실패` instead of a zero. | `check.go` — `checkWinning()` (`[]WinningResult, bool`), `aggregateLedgerIncremental()` |

**Anti-patterns:**
- Don't mix patterns in one function (sometimes error, sometimes outcome).
- Don't discard a domain error with `_` to make a step "non-critical" without a deliberate decision and a notification/log.

## Dates

- A date from outside the run (env, checkpoint, site response) goes through `datekst.ParseYmd` before any comparison or arithmetic. Inside the run every date is `YYYY-MM-DD`; the other `datekst` functions panic on anything else.

## HTTP Client

- Domain functions receive `*httpclient.Client` — they never call `net/http` directly.
- The client wraps an injectable `Doer`; tests construct it via `httpclient.NewWithDoer(stub)` so the real cookie/redirect logic is exercised without mocking our own code.
- The client sends the browser `User-Agent` on every request; header maps never list it.
- Redirect following is manual (the real client uses `http.ErrUseLastResponse`). Inspect `Location` headers explicitly (`auth.go fetchWithRedirects`).

## Logging

- All logging uses `internal/logger` (JSON lines). Never call `fmt.Println`/`log.Print` for production logging.
- Debug logs are gated by `DEBUG=true`. Log at the site of the event with enough structured context to diagnose without a debugger.
- Never log secrets or cookie values (see the cookie-overwrite warning, which logs the name only). Pass request errors through `httpclient.StripURL` when the URL embeds a credential or secret ID.

## Package Structure

- Domain logic lives in `internal/dhlottery` as unexported functions; the exported facade `Client` assembles them into workflow steps.
- Leaf packages (`env`, `format`, `datekst`, `dherr`, `logger`, `constants`) import nothing else in the repo, except that `logger` reads `DEBUG` through `env`.
- New domain functions follow the pattern: accept `*httpclient.Client` + typed params → return a typed result or a `dherr.Error`.

## Naming

| Element | Pattern | Example |
|---------|---------|---------|
| Files | `snake_case.go` | `pension_reserve.go` |
| Exported identifiers | `PascalCase` | `EncryptElQ`, `Client`, `Currency` |
| Unexported identifiers | `camelCase` | `checkDeposit`, `purchaseLottery` |
| Types | `PascalCase` | `AccountInfo`, `WinningResult` |
| Constants | `PascalCase` (exported) / `camelCase` (pkg) | `TotalPurchaseCost`, `loginURL` |
| Env vars | `SCREAMING_SNAKE_CASE` | `TELEGRAM_BOT_TOKEN` |
| Test files | Same as source + `_test.go` | `auth_test.go` |

## Tests

- Tests are colocated with source (`internal/dhlottery/buy_test.go`).
- Drive the real client through `testutil.StubDoer` — never mock internal functions. Pension tests use real crypto and decrypt requests server-side in the stub.
- Capture logs with `testutil.CaptureLogs` and compare whole `Entries`; use `String` only to assert that a value never appears.
- Test IDs in comments (e.g., `TEST-AUTH-001`) are informational; don't add new ones unless the suite enforces them.
