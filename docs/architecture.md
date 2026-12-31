# Architecture

## Overview

DHLottery automation: session init → login → check deposit → if sufficient: (pension reserve → lotto purchase) → check winning → lifetime settlement → Telegram notification.

In-memory cookies only. The one piece of external state is an optional ledger checkpoint in a secret GitHub gist (`internal/checkpoint`): settled lifetime totals up to today−35d, so a run queries the ledger only since then, except the first Monday of a month, which rescans everything. Missing/corrupt/unconfigured → full rescan from `LEDGER_START_DATE`; results are identical either way. The same gist also receives `undelivered-notification.md` — the combined message, overwritten whenever the final Telegram send fails (run logs are public, so the content goes only there). Platform: GitHub Actions scheduled (every Monday 01:00 UTC = KST 10:00).

Core workflow: `init session → login → check deposit → (charge init + warn) or (pension reserve → purchase) → check winning → aggregate ledger (주간 결산) → notify`

Non-critical operations (charge init, pension reserve, winning check, Telegram failures) do not abort the workflow. The worker reports collected errors and Telegram delivery separately after the combined send. Scheduled and manual runs use one concurrency group. See [purchase safety](runbook.md#purchase-safety) for the limits of the account checks.

## Layer Map

```
cmd/worker/main.go              ← GitHub Actions entry point (run() int)
  └─ internal/workflow          ← Orchestrator (RunWorkflow)
       ├─ internal/checkpoint   ← Ledger checkpoint Load/Save + undelivered notification (GitHub gist)
       ├─ notify/telegram.go    ← Single combined send at the end of the run
       └─ dhlottery.Client      ← Facade (internal/dhlottery/client.go)
            ├─ auth.go              ← Login (RSA, cookie-based session)
            ├─ account.go           ← Balance/round info
            ├─ charge.go            ← Deposit check; opens the charge page when short (no payment)
            ├─ buy.go               ← Lotto purchase (5 games, auto)
            ├─ pension_reserve.go   ← Pension 720+ reservation
            ├─ pension_crypto.go    ← Encryption for pension API
            ├─ check.go             ← Winning check + ledger aggregation (full / incremental)
            └─ notify.Collector     ← Collects all notifications

cmd/realtest/main.go            ← Manual read-only smoke test (realtest.yml)
  ├─ dhlottery.Client           ← Login, account info, winning check, ledger; never buys, reserves or sends
  └─ internal/checkpoint        ← Load only
```

## Dependency Rules

1. **Domain package** (`internal/dhlottery`) depends on the concrete `*httpclient.Client`, which takes an injectable `Doer` so tests drive it with fakes (no client mock).
2. **Notification** flows one way: domain → `notify.Collector` → `workflow` → `notify.SendCombinedNotification`. Domain code never sends directly.
3. **Types** live with their package — domain types in `internal/dhlottery/types.go`, payloads in `internal/notify`, the HTTP `Response` in `internal/httpclient`.
4. **Leaf packages** (`internal/{env,format,datekst,dherr,logger,constants}`) depend on nothing else in the repo, except that `logger` reads `DEBUG` through `env`, keeping the import graph acyclic.

## Module Registry

| Package / file | Responsibility | Key exports |
|----------------|---------------|-------------|
| `cmd/worker/main.go` | Process entry | `run() int`, `main()` |
| `cmd/realtest/main.go` | Read-only check against the live site | `run() int`, `main()` |
| `internal/workflow` | Orchestration | `RunWorkflow()` |
| `internal/dhlottery/client.go` | Facade | `Client` |
| `internal/dhlottery/auth.go` | Authentication | `login()` |
| `internal/dhlottery/account.go` | Account info | `getAccountInfo()` |
| `internal/dhlottery/charge.go` | Deposit management | `checkDeposit()` |
| `internal/dhlottery/buy.go` | Lotto purchase | `purchaseLottery()` |
| `internal/dhlottery/pension_reserve.go` | Pension 720+ | `reservePensionNextWeek()` |
| `internal/dhlottery/pension_crypto.go` | Encryption | `EncryptElQ`/`DecryptElQ` |
| `internal/dhlottery/check.go` | Winning check, ledger aggregation | `checkWinning()`, `LedgerStartDate()`, `aggregateLedgerIncremental()`, `CheckpointResumable()` |
| `internal/checkpoint` | Ledger checkpoint + undelivered notification in secret gist | `Checkpoint`, `Configured`, `Load`, `Save`, `SaveUndelivered` |
| `internal/httpclient` | HTTP client, shared retry helpers | `New`, `NewWithDoer`, `Client`, `Response`, `Doer`, `Retry`, `TransientStatus`, `StripURL` |
| `internal/notify/telegram.go` | Telegram API | `SendCombinedNotification`, `FormatCombined` |
| `internal/notify/collector.go` | Collect payloads | `Collector` |
| `internal/logger` | Logging | `Debug`/`Info`/`Warn`/`Error` (JSON line) |
| `internal/env` | Env boundary | `Get`, `Validate`, `Debug` |
| `internal/dherr` | Error types | `Error`, `New`/`NewAuth`, `WrapAuth`, `Code` |
| `internal/format` | KRW amounts | `Currency` |
| `internal/datekst` | Date helpers | KST date utilities |
| `internal/constants` | Business constants | Amounts, counts, User-Agent |
| `internal/testutil` | Test fake `Doer`, log capture | `StubDoer`, `Sequence`, `CaptureLogs` |

## Porting Decisions (TS → Go, 2026)

The Go port preserves observable behavior. A few deliberate choices differ from
the original TypeScript and are intentional improvements, validated by an
adversarial TS-vs-Go diff review:

- **RSA**: `crypto/rsa.EncryptPKCS1v15` (hex output) replaces node-forge. Padding
  is randomized, so ciphertext is not byte-comparable; correctness is via
  pubkey-parse + server acceptance.
- **EL `q` URL-decode**: uses `url.PathUnescape` (not `QueryUnescape`) to match
  JS `decodeURIComponent` — a literal `+` in the server's raw base64 is preserved
  rather than turned into a space.
- **Telegram credentials**: read inside the retry loop; a missing/empty token
  yields no outbound request (matching the original throw-and-retry), instead of
  sending a malformed request.
- **Stricter numeric parsing** (improvement): `ltEpsd`/`crntEntrsAmt` decode into
  Go `int`, rejecting non-integer JSON numbers the TS would have accepted. Real
  API values are always integers.
- **Empty-name `Set-Cookie`** (improvement): cookies with an empty name are
  dropped rather than stored and serialized as `=value`.
- **Logging**: `log/slog`-style JSON lines via `internal/logger`; debug gated by
  `DEBUG=true`.

## Business Rules

- **Minimum balance**: 10,000 KRW (`WeeklyCombinedRequiredBalance`: lotto 5,000 + pension reserve 5,000). If insufficient: charge init + warning; both the pension reserve and the lotto purchase are skipped.
- **Purchase**: 5 auto-pick games, 5,000 KRW total. Only submit after a complete recent ledger lookup rules out a visible order for this round.
- **Winning check**: Previous week (Mon–Sun, KST). All wins (lotto + pension), detected on `ltWnAmt > 0`, are added up as `지난주 당첨` in the weekly settlement; there is no separate notification for a win.
- **Pension reserve**: Next week's round, auto-reserved (el.dhlottery.co.kr).

## Key Decisions

- **RSA login (2026-01)**: Plaintext → RSA PKCS#1 v1.5 encryption (`crypto/rsa`). Uses `securityLoginCheck.do`.
- **Cookie (2026-01)**: `JSESSIONID` → `DHJSESSIONID`. Login success: 3xx Location contains `loginSuccess.do`, `userId` cookie present, or body contains `isLoggedIn = true`.
- **Domain (2026-01)**: `dhlottery.co.kr` non-www → `www.dhlottery.co.kr` 301. Session/RSA init follows any 3xx, for at most 5 requests.
- **Login response mode**: manual redirect. A 3xx to `loginSuccess.do` is success; one to `ExpryPswdNoti` (password older than 90 days) means valid credentials, so the change is deferred and the login finished (2026-07).
- **Lottery round fetch (2026-01)**: HTML → `/lt645/selectThsLt645Info.do` JSON API (`ltEpsd` field). HTML unparseable (JS-rendered).
- **Balance fetch (2026-01)**: `/mypage/home` HTML → `/mypage/selectUserMndp.do` JSON API (`crntEntrsAmt` field).
- **Purchase request (2026-01)**: `execBuy.do` now requires `saleMdaDcd=10`, `ROUND_DRAW_DATE`, `WAMT_PAY_TLMT_END_DT`, and `Origin`/`Referer`/`X-Requested-With` headers.
- **Winning check redirect**: On 3xx, fail the check without parsing (200-only); the settlement shows `조회 실패`.
- **Winning ledger migration (2026-01)**: `/myPage.do?method=lottoBuyList` HTML page retired (302→`/errorPage`); winning detection had silently returned empty since `ed82c21`. Migrated to `/mypage/selectMyLotteryledger.do` JSON API (lotto + pension). Win detected on `ltWnAmt > 0` (null=undrawn, 0=lost), not on `wnRnk` — winning-row `wnRnk` encoding is not observable from lost/undrawn data.
- **el.dhlottery.co.kr cookie**: Uses `JSESSIONID`; falls back to `DHJSESSIONID` if absent.
