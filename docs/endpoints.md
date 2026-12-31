# External Endpoints

All endpoints verified against current source code (2026-04-28).

## Base Domains

| Domain | Purpose |
|--------|---------|
| `https://www.dhlottery.co.kr` | Main site (session, login, account, purchase, winning) |
| `https://ol.dhlottery.co.kr` | Lotto purchase socket/buy APIs |
| `https://el.dhlottery.co.kr` | Pension 720+ reservation |
| `https://api.telegram.org` | Notification delivery |

Non-www (`dhlottery.co.kr`) redirects to `www` with 301. Always use `www` as base.

## Session & Authentication (`internal/dhlottery/auth.go`)

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/login` | GET | Session init — acquires `DHJSESSIONID` cookie (2026-01: renamed from `JSESSIONID`) |
| `/login/selectRsaModulus.do` | GET | Fetch RSA public key (`rsaModulus`, `publicExponent`) |
| `/login/securityLoginCheck.do` | POST | Submit RSA-encrypted credentials; success = 302 to `loginSuccess.do` or `userId` cookie |
| `/mbrsrvc/nxtChngProc.do` | POST | Defer ("다음에 변경") a due password change; `{data:{resultCnt}}`, `resultCnt>0` = deferred |
| `/login/loginSuccess.do?returnUrl=/main` | GET | Finalize session after a deferral (sets `userId` cookie) |

**2026-01 change:** Plaintext POST login → RSA PKCS#1 v1.5 encryption (Go `crypto/rsa`, compatible with DHLottery jsbn.js). Cookie renamed JSESSIONID → DHJSESSIONID. Session/RSA init follows up to 5 redirects (301/302).

**2026-07 change:** When the account password is >90 days old, a *valid* login 302-redirects to `/mbrsrvc/ExpryPswdNoti` (password-expiry notice) instead of `loginSuccess.do`, so the old success check fell through to `AUTH_UNEXPECTED_RESPONSE`. `login` now detects `ExpryPswdNoti`, POSTs `nxtChngProc.do` to defer, then GETs `loginSuccess.do` to finalize (userId cookie). If the site refuses the deferral (`resultCnt<=0`, e.g. KISA forced change) → `AUTH_PASSWORD_CHANGE_REQUIRED` telling the user to change the password manually. The deferral persists for a window, so subsequent logins take the normal `loginSuccess.do` path until the notice reappears.

## Account Info (`internal/dhlottery/account.go`)

| Endpoint | Method | Purpose | Key field |
|----------|--------|---------|-----------|
| `/mypage/selectUserMndp.do` | GET | Balance (JSON API) | `data.data.userMndp.crntEntrsAmt` |
| `/lt645/selectThsLt645Info.do` | GET | Current lottery round (JSON API) | `data.data.result.ltEpsd` |

**2026-01 change:** `/mypage/home` HTML unparseable (JS-rendered) → `/mypage/selectUserMndp.do` JSON API. `/common.do?method=main` → `/lt645/selectThsLt645Info.do` JSON API.

## Purchase (`internal/dhlottery/buy.go`)

Base: `https://ol.dhlottery.co.kr/olotto/game`

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/egovUserReadySocket.json` | POST | Ready socket (pre-purchase handshake) |
| `/execBuy.do` | POST | Execute purchase; requires `saleMdaDcd=10`, `ROUND_DRAW_DATE` (YYYY/MM/DD), `WAMT_PAY_TLMT_END_DT` (추첨일+1년+1일) |

Both require `Origin`, `Referer`, `X-Requested-With` headers.

Before the handshake, read the paginated ledger described below from seven days
before today through today (KST). Match `ltGdsCd=LO40` and the current `ltEpsd`
even for undrawn orders. Pension rows (`LP72`) are separate. An unreadable
product or lotto round, non-null result code or any inconsistent count blocks submission.
The worker never retries either order POST (`execBuy.do` or `addMyReserve.do`).

## Charge Init (`internal/dhlottery/charge.go`)

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/kbank.do?method=kbankProcess&PayMethod=VBANK&...` | GET | K-Bank virtual account charge page init (access only — no payment executed) |

## Winning Check (`internal/dhlottery/check.go`)

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/mypage/selectMyLotteryledger.do` | GET | Purchase/winning ledger (JSON). Covers lotto (`LO40`) and pension (`LP72`). 200 only; any other status fails the lookup after logging, with the single transient retry described below, and the settlement shows `조회 실패`. |

Query params: `srchStrDt`/`srchEndDt` (YYYYMMDD, previous KST week plus 35 preceding days of orders), `pageNum` starting at 1 and paged via `data.total`, `recordCountPerPage=50`, plus empty `sort`/`ltGdsCd`/`winResult`/`lramSmam`. Headers mirror the RSA-key fetch (`Accept: application/json…`, `X-Requested-With`, `ajax: true`, `Referer: /mypage/mylotteryledger`).

Response: `data.list[]` rows. Weekly results include only draws (`epsdRflDt`, observed as YYYY-MM-DD, also accepted as YYYYMMDD) from the previous Monday through Sunday, so earlier reservations count once in their draw week. A missing or invalid draw date on a winning row fails the weekly check. Lifetime aggregation does not depend on draw dates. A win is detected on `ltWnAmt > 0` (`null` = undrawn, `0` = lost). Fields used: `ltEpsd` (round), `ltGdsNm` (product), `ltWnAmt` (prize), `wnRnk` (rank, may be null), `prchsQty` (games ordered). A page whose `data.total` is negative (with or without rows), a page whose `data.total` is 0 although rows were read (on that page or an earlier one), or an empty page before `total` rows, fails the check with a `ledger_total_anomaly` error.

**Empty ledger (observed live, realtest 2026-12-25, 5 single-day windows without orders):** the site still sends both fields: `{"data": {"list": [], "total": <number>}, "resultCode": null, "resultMessage": null}`. The probe records types only, so the number itself was not printed; the parser needs it to be 0. A body whose `data.total` or `data.list` is missing or null (`{"data":{}}`) is therefore not an empty ledger: the page fetch fails without a retry (`ledger_page_fetch_failed`).

**Lifetime settlement (same endpoint, `aggregateLedgerIncremental` with a nil checkpoint for a full scan):** the weekly 주간 결산 block recomputes cumulative purchase (Σ `prchsQty` × 1000, covering both LO40 `prchsQty=5` and LP72 `prchsQty=1`×5-rows-per-reserve) and cumulative winning (Σ `ltWnAmt`>0). The API **silently caps a single query's date span** — `srchStrDt..srchEndDt` over ~180 days returns an empty list (200, `total=0`); 90 days works. So the `[LEDGER_START_DATE, today]` range (default `20200101`, optional env) is walked in **contiguous non-overlapping 90-day windows** (newest first, each paged via `data.total`). Weekly runs resume from the gist checkpoint (below) instead of rescanning from the start date; a full scan and an incremental run produce identical totals. A page fetch that fails transiently (transport error or `httpclient.TransientStatus`: 408/425/429/500/502/503/504) is retried once after a 500 ms backoff, logged as `ledger_retry_attempt` (warn); other statuses, redirects, unparseable bodies, and JSON bodies whose `data.total` or `data.list` is missing or null (including a missing `data`) fail without a retry (the weekly check uses the same fetch). A page whose `data.total` disagrees with its rows logs `ledger_total_anomaly`. Realtest (full scans from `20200101`, 2026-10) showed `total` always matches the row count, so the anomalies that mean rows went missing — a negative `total` on any page, `total=0` although rows were read (on that page or an earlier one), or an empty page before `total` rows — fail the window (error); those that lose no rows — more rows than `total`, `total` changing to another positive value between pages — only warn and complete. A window whose 200-page backstop runs out before `data.total` rows is treated as an error. Non-fatal & all-or-nothing: any window error returns `ok=false` and the settlement shows 누적/결산 as `조회 실패` rather than a partial total.

**Incremental checkpoint (`aggregateLedgerIncremental`, `internal/checkpoint`):** the ledger's date filter is the order date (`eltOrdrDt`), so a recent row can still be undrawn (`ltWnAmt=null`; a pension reserve draws ~10 days after ordering). Only rows ordered on or before **today−35 days** (`ledgerSettleLagDays`) are folded into the checkpoint `{version, start, through, purchase, winning}` (dates `YYYY-MM-DD`); each run queries `(through, today−35d]` to advance it plus `(today−35d, today]` live — ~2 requests instead of ~27. The checkpoint is ignored (full scan, `checkpoint_invalid` warn) when `start` ≠ the current `LEDGER_START_DATE`, `through` is malformed, before `start`, or after the settled cutoff, or totals are negative. It advances only when the settled delta has rows (an empty delta — no purchases or a silently empty response — keeps `through`, so the span is re-queried next run), is written only on `ok=true` and when changed, and a write failure only logs. A missing or null `purchase` or `winning` total triggers a full scan (`checkpoint_load_failed`). An explicit zero is valid. A checkpoint whose `version` ≠ `schemaVersion` (including one saved before versioning) is rejected on load (`checkpoint_load_failed` → full scan); bump `schemaVersion` whenever the aggregation rules change. On a run whose KST day-of-month is ≤ 7 (the month's first Monday) the workflow does a full scan instead of resuming (`checkpoint_forced_rescan` info) and saves the fresh checkpoint — so a settled delta undercounted by a bad read is overwritten within a month instead of frozen in; if that full scan fails it falls back to the resume. On any run, a new checkpoint whose purchase or winning total is below the stored one for the same `start` is not saved (`checkpoint_drift` warn): settled totals never legitimately shrink, so the drop means a window came back short. The run log is public, so that entry holds only `prevThrough`, `nextThrough` and the names of the totals that fell (`shrank`: `purchase`, `winning`), never an amount. Each gist `GET`/`PATCH` is retried once (`httpclient.Retry`) on a transport error, `httpclient.TransientStatus`, or a GitHub rate limit (429, or 403 with `Retry-After` / `x-ratelimit-remaining: 0`): the retry waits 500 ms, or GitHub's `Retry-After` / time until `x-ratelimit-reset` + 1 s; a requested wait over 10 s (`maxRateLimitWait`) skips the retry (`checkpoint_rate_limited` warn). A bare 403 (permission), or an exhausted limit with no parseable reset, is not retried. Transport errors are logged without the request URL (it embeds the gist ID). `cmd/realtest` calls `AggregateLedgerIncremental` with no checkpoint (full scan through the production settled/tail split), then — when `GIST_TOKEN`/`GIST_ID` are set — loads the checkpoint read-only, resumes from it, and exits 1 if the load fails, the checkpoint would not be resumed (`dhlottery.CheckpointResumable`), or the incremental totals differ from the full scan's. It never saves (`cmd/realtest/save_ban_test.go`). It also queries each of the past 7 days on its own and prints the structure (key names and JSON types) of the bodies without rows. Its log is public, so it prints pass/fail, counts, dates and structure only, never an amount or an account value (`cmd/realtest/output_test.go`).

GitHub gist API (`https://api.github.com/gists/{GIST_ID}`, headers `Authorization: Bearer $GIST_TOKEN`, `Accept: application/vnd.github+json`, `X-GitHub-Api-Version: 2022-11-28`, `User-Agent: dhlottery-worker`): `GET` reads file `ledger-checkpoint.json` from `files`; `PATCH` with `{"files":{"ledger-checkpoint.json":{"content":"<json>"}}}` writes it. Unset `GIST_TOKEN`/`GIST_ID` disables checkpointing (full scan every run, no writes).

**2026-01 change:** the legacy `/myPage.do?method=lottoBuyList` HTML page was retired and now 302-redirects to `/errorPage`; winning detection had been silently returning empty since then. Migrated to this JSON ledger API (mirrors the balance/round HTML→JSON migration).

## Pension 720+ Reservation (`internal/dhlottery/pension_reserve.go`)

Base: `https://el.dhlottery.co.kr`

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/game/TotalGame.jsp?LottoId=LP72` | GET | Session warm-up (el 도메인 쿠키 획득) |
| `/game/pension720/reserveGame.jsp` | GET | 예약 페이지 (CSRF 토큰, 중복 확인) |
| `/roundRemainTime.do` | POST (AJAX) | Remaining time check (validates reservation window); an answer without a real `DRAW_DATE` stops the reserve (`PENSION_INVALID_DRAW_DATE`) |
| `/checkDeposit.do` | POST (AJAX) | Balance check (before reservation) |
| `/checkMyReserve.do` | POST (AJAX) | Duplicate reservation check |
| `/addMyReserve.do` | POST (AJAX) | Submit reservation |

`el.dhlottery.co.kr` uses `JSESSIONID` cookie; falls back to `DHJSESSIONID` if absent.

## Telegram (`internal/notify/telegram.go`)

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `https://api.telegram.org/bot{TELEGRAM_BOT_TOKEN}/sendMessage` | POST | Send notification (all workflow results combined into one message) |
