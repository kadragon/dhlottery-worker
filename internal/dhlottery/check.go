package dhlottery

import (
	"encoding/json"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/checkpoint"
	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/datekst"
	"github.com/kadragon/dhlottery-worker/internal/env"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
)

// 2026-01: the legacy lottoBuyList HTML page (myPage.do?method=lottoBuyList)
// was retired and now 302-redirects to /errorPage. Purchase/winning history is
// served by this JSON ledger API, which covers both lotto (LO40) and pension
// (LP72) in one feed.
const winningLedgerURL = "https://www.dhlottery.co.kr/mypage/selectMyLotteryledger.do"

// ledgerWindow is the order-date span of one ledger query, as requested and
// logged (YYYYMMDD), with its page size.
type ledgerWindow struct {
	strDt, endDt   string
	perPage        int
	beforePurchase bool
}

// fields adds the window to the fields of a log entry about it.
func (w ledgerWindow) fields(fields logger.Fields) logger.Fields {
	fields["srchStrDt"], fields["srchEndDt"] = w.strDt, w.endDt
	return fields
}

func (w ledgerWindow) requestPage(client *httpclient.Client, page int) (*httpclient.Response, error) {
	q := url.Values{}
	q.Set("srchStrDt", w.strDt)
	q.Set("srchEndDt", w.endDt)
	q.Set("sort", "")
	q.Set("ltGdsCd", "")
	q.Set("winResult", "")
	q.Set("lramSmam", "")
	q.Set("pageNum", strconv.Itoa(page))
	q.Set("recordCountPerPage", strconv.Itoa(w.perPage))
	return client.Fetch(winningLedgerURL+"?"+q.Encode(), httpclient.RequestOptions{
		Headers: siteJSONHeaders("https://www.dhlottery.co.kr/mypage/mylotteryledger"),
	})
}

// ledgerResponse is the /mypage/selectMyLotteryledger.do payload. The site sends
// data.total and data.list even for a window without rows, so page tells a
// missing one (nil) from an empty ledger.
type ledgerResponse struct {
	ResultCode json.RawMessage `json:"resultCode"`
	Data       struct {
		Total *int         `json:"total"`
		List  []*ledgerRow `json:"list"`
	} `json:"data"`
}

// page returns the page, or false when total or list is missing or null.
func (r ledgerResponse) page() (ledgerPage, bool) {
	if r.Data.Total == nil || r.Data.List == nil {
		return ledgerPage{}, false
	}
	return ledgerPage{Total: *r.Data.Total, List: r.Data.List}, true
}

// ledgerPage is one page of a window. Total counts the rows of the whole window.
type ledgerPage struct {
	Total int
	List  []*ledgerRow
}

// ledgerRow is one purchase/winning record. A null ltWnAmt or wnRnk reads as 0.
type ledgerRow struct {
	LtGdsCd   string `json:"ltGdsCd"`
	LtGdsNm   string `json:"ltGdsNm"`
	LtEpsd    int    `json:"ltEpsd"`
	LtWnAmt   int    `json:"ltWnAmt"`
	WnRnk     int    `json:"wnRnk"`
	EpsdRflDt string `json:"epsdRflDt"`
	PrchsQty  int    `json:"prchsQty"`
}

// prize returns the amount won in KRW, or 0 for a row that lost (ltWnAmt 0) or
// is not drawn yet (null). A win is a prize above 0, not a wnRnk: how the site
// encodes wnRnk on winning rows cannot be seen in lost and undrawn ones.
func (r ledgerRow) prize() int {
	return max(r.LtWnAmt, 0)
}

// extractWins returns wins drawn in [start, end]. A prize without a valid
// draw date cannot be assigned to a week, so discard the partial result.
func extractWins(rows []*ledgerRow, start, end string) ([]WinningResult, bool) {
	var wins []WinningResult
	for _, row := range rows {
		prize := row.prize()
		if prize == 0 {
			continue
		}
		draw, err := datekst.ParseYmd(row.EpsdRflDt)
		if err != nil {
			return nil, false
		}
		if draw < start || draw > end {
			continue
		}
		wins = append(wins, WinningResult{
			RoundNumber: row.LtEpsd,
			Rank:        row.WnRnk,
			PrizeAmount: prize,
			Product:     row.LtGdsNm,
		})
	}
	return wins, true
}

// compactYmd converts YYYY-MM-DD to YYYYMMDD, the ledger API's date format.
func compactYmd(date string) string { return strings.ReplaceAll(date, "-", "") }

// checkWinning returns wins drawn in the previous KST week (lotto and
// pension). A failed fetch, invalid winning draw date, paging error or
// inconsistent row count can fail the check (ok=false). This differs from a week
// without wins. Non-fatal by design: the caller shows either in the weekly
// settlement, so this function does not push payloads.
func checkWinning(client *httpclient.Client, now time.Time) (wins []WinningResult, ok bool) {
	const perPage = 50
	r := datekst.CalculatePreviousWeekRange(now)

	// The API filters orders, so include earlier reservations that drew last week.
	start := datekst.AddDaysToYmd(r.StartDate, -ledgerSettleLagDays)
	rows, ok := fetchLedgerRows(client, start, r.EndDate, perPage)
	if ok {
		wins, ok = extractWins(rows, r.StartDate, r.EndDate)
	}
	if !ok {
		logger.Error("Winning check failed (non-fatal)", logger.Fields{logger.FieldEvent: "winning_check_failed"})
	}
	return wins, ok
}

// ledgerWindowDays is the per-query date span. The ledger API silently returns
// an empty list (200, total=0) when srchStrDt..srchEndDt exceeds its limit
// (empirically between 90 and 180 days; 90 confirmed working). sumRange
// therefore walks the range in non-overlapping windows of this size.
const ledgerWindowDays = 90

// ledgerMaxPages is the per-window paging backstop for a server that ignores
// pageNum or returns a bogus data.total.
const ledgerMaxPages = 200

// ledgerRetryDelay is the backoff before the single retry of a failed ledger
// page fetch. ledgerSleep is the seam tests stub.
const ledgerRetryDelay = 500 * time.Millisecond

var ledgerSleep = time.Sleep

// ledgerSettleLagDays is how far behind today the checkpoint's settled cutoff
// trails. The ledger filters by order date, so a row ordered near today can
// still be undrawn (ltWnAmt=null; a pension reserve draws ~10 days after
// ordering). Only rows at least this old are folded into the checkpoint, so a
// later win is never lost to an incremental query that no longer covers it.
const ledgerSettleLagDays = 35

// LedgerStartDate is where the lifetime range begins: LEDGER_START_DATE as set,
// or the default. Validation stays in validLedgerStart so malformed overrides
// fail the scan.
func LedgerStartDate() string {
	if v, err := env.Get("LEDGER_START_DATE"); err == nil {
		return v
	}
	return constants.DefaultLedgerStartDate
}

// aggregateLedgerIncremental sums lifetime purchases and winnings over
// [startDate, now]. It resumes from prev when it is a valid checkpoint for
// startDate, querying only (prev.Through, now]. An absent or invalid prev
// falls back to a full scan from startDate. It returns the checkpoint to
// persist — totals over [startDate, today-ledgerSettleLagDays] — or nil when
// nothing has settled yet or on failure (ok=false, all-or-nothing).
func aggregateLedgerIncremental(client *httpclient.Client, startDate string, now time.Time, prev *checkpoint.Checkpoint) (LedgerSummary, *checkpoint.Checkpoint, bool) {
	start, ok := validLedgerStart(startDate)
	if !ok {
		return LedgerSummary{}, nil, false
	}
	today, settled := ledgerCutoffs(now)
	if start > today {
		return LedgerSummary{}, nil, true // start in the future: genuinely nothing to sum
	}

	from := start // the first day not summed yet
	var purchase, winning int
	var next *checkpoint.Checkpoint
	if through, ok := resumableThrough(prev, start, settled); ok {
		next = prev
		from = datekst.AddDaysToYmd(through, 1)
		purchase, winning = prev.Purchase, prev.Winning
	} else if prev != nil {
		logger.Warn("Ledger checkpoint invalid; falling back to full scan", logger.Fields{
			logger.FieldEvent: "checkpoint_invalid", "start": prev.Start, "through": prev.Through,
		})
	}

	if from <= settled {
		before := purchase
		purchase, winning, ok = sumRange(client, from, settled, purchase, winning)
		if !ok {
			return LedgerSummary{}, nil, false
		}
		// An empty settled delta (no purchases, or a silently empty response)
		// does not advance the checkpoint: the span is re-queried next run, so
		// a bad read is never frozen in. Changing how rows are summed here or in
		// sumRange invalidates stored totals: bump checkpoint.schemaVersion.
		if purchase > before {
			next = &checkpoint.Checkpoint{
				Start:    start,
				Through:  settled,
				Purchase: purchase,
				Winning:  winning,
			}
		}
		from = datekst.AddDaysToYmd(settled, 1)
	}

	purchase, winning, ok = sumRange(client, from, today, purchase, winning)
	if !ok {
		return LedgerSummary{}, nil, false
	}
	return LedgerSummary{CumulativePurchase: purchase, CumulativeWinning: winning}, next, true
}

// ledgerCutoffs returns today and the settled cutoff (today −
// ledgerSettleLagDays), both YYYY-MM-DD in KST.
func ledgerCutoffs(now time.Time) (today, settled string) {
	today = datekst.FormatKstYmd(now)
	return today, datekst.AddDaysToYmd(today, -ledgerSettleLagDays)
}

// CheckpointResumable reports whether AggregateLedgerIncremental would resume
// from cp rather than fall back to a full scan, so a caller comparing the two
// paths (cmd/realtest) can tell a real resume from a second full scan.
func CheckpointResumable(cp *checkpoint.Checkpoint, now time.Time) bool {
	start, ok := validLedgerStart(LedgerStartDate())
	if !ok {
		return false
	}
	_, settled := ledgerCutoffs(now)
	_, ok = resumableThrough(cp, start, settled)
	return ok
}

// validLedgerStart returns startDate as YYYY-MM-DD. A malformed
// LEDGER_START_DATE (e.g. "foo", unpadded "2026-6-1") must not slip through
// the lexical date comparisons and yield a zero summary tagged as real, so it
// is rejected.
func validLedgerStart(startDate string) (string, bool) {
	start, err := datekst.ParseYmd(startDate)
	if err != nil {
		logger.Error("Ledger aggregate failed (non-fatal)", logger.Fields{
			logger.FieldEvent: "ledger_invalid_start", logger.FieldError: err.Error(),
		})
		return "", false
	}
	return start, true
}

// resumableThrough returns the date cp has settled through when cp can seed an
// incremental run: same start date, a well-formed Through within
// [start, settled], and non-negative totals. A Through past the settled cutoff
// may have folded in undrawn rows.
func resumableThrough(cp *checkpoint.Checkpoint, start, settled string) (through string, ok bool) {
	if cp == nil || cp.Purchase < 0 || cp.Winning < 0 {
		return "", false
	}
	cpStart, err := datekst.ParseCheckpointYmd(cp.Start)
	if err != nil || cpStart != start {
		return "", false
	}
	through, err = datekst.ParseCheckpointYmd(cp.Through)
	if err != nil || through < start || through > settled {
		return "", false
	}
	return through, true
}

// sumRange adds orders in [start, end] to the running totals. Include the
// starting balance in every overflow check, even for the unsettled tail.
// The span is walked in ledgerWindowDays windows, newest first (the API caps a
// single query's date range), each window paged via data.total. Returns
// ok=false if any window fails.
func sumRange(client *httpclient.Client, start, end string, purchase, winning int) (int, int, bool) {
	const (
		maxWindows = 400 // backstop (~98 years) against a pathological loop
		perPage    = 100
	)

	winEnd := end
	for w := 0; w < maxWindows; w++ {
		winStart := datekst.AddDaysToYmd(winEnd, -(ledgerWindowDays - 1))
		if winStart < start {
			winStart = start
		}

		rows, ok := fetchLedgerRows(client, winStart, winEnd, perPage)
		if !ok {
			return 0, 0, false
		}
		for _, row := range rows {
			if row.PrchsQty <= 0 {
				logger.Error("Ledger order has no valid purchase quantity", logger.Fields{
					logger.FieldEvent: "ledger_invalid_quantity", "srchStrDt": compactYmd(winStart), "srchEndDt": compactYmd(winEnd),
				})
				return 0, 0, false
			}
			prize := row.prize()
			if row.PrchsQty > (math.MaxInt-purchase)/constants.CostPerGame || prize > math.MaxInt-winning {
				logger.Error("Ledger total exceeds integer range", logger.Fields{
					logger.FieldEvent: "ledger_total_overflow", "srchStrDt": compactYmd(winStart), "srchEndDt": compactYmd(winEnd),
				})
				return 0, 0, false
			}
			purchase += row.PrchsQty * constants.CostPerGame
			winning += prize
		}

		if winStart <= start {
			// Reached the start date: the only legitimate completion.
			return purchase, winning, true
		}
		winEnd = datekst.AddDaysToYmd(winStart, -1) // next window ends the day before
	}

	// Backstop exhausted without reaching start: the accumulated total is
	// partial, so report failure rather than presenting it as a complete sum.
	logger.Error("Ledger aggregate incomplete (non-fatal)", logger.Fields{
		logger.FieldEvent: "ledger_backstop_exhausted", logger.FieldStatus: maxWindows,
	})
	return 0, 0, false
}

// fetchLedgerRows returns every row ordered in [start, end] (YYYY-MM-DD, at most
// ledgerWindowDays apart), paging via data.total. ok=false means the rows
// are incomplete and the failure is logged: a page fetch failed (after one
// retry), the ledgerMaxPages backstop ran out before data.total rows were read,
// or data.total contradicts the rows (a negative total on any page, a
// zero total once rows were read, or an empty page before total rows arrived). A partial read is never returned as complete.
func fetchLedgerRows(client *httpclient.Client, start, end string, perPage int) (all []*ledgerRow, ok bool) {
	w := ledgerWindow{strDt: compactYmd(start), endDt: compactYmd(end), perPage: perPage}
	return w.fetchRows(client)
}

// A count anomaly tolerated for reporting cannot clear a round for purchase.
func (w ledgerWindow) fetchRows(client *httpclient.Client) (all []*ledgerRow, ok bool) {
	var total int
	for page := 1; page <= ledgerMaxPages; page++ {
		p, fetchOK := w.fetchPageWithRetry(client, page)
		if !fetchOK || w.unusableTotal(page, p, len(all)) {
			return nil, false
		}
		if page > 1 && p.Total != total {
			w.logTotalAnomaly(w.beforePurchase, "total_changed", page, p, len(all))
			if w.beforePurchase {
				return nil, false
			}
		}
		total = p.Total // later checks follow the server's latest count
		if len(p.List) == 0 && len(all) < total {
			w.logTotalAnomaly(true, "empty_page_before_total", page, p, len(all))
			return nil, false
		}
		all = append(all, p.List...)
		if total > 0 && len(all) > total {
			w.logTotalAnomaly(w.beforePurchase, "rows_exceed_total", page, p, len(all))
			if w.beforePurchase {
				return nil, false
			}
		}
		if len(all) >= total {
			return all, true
		}
	}

	logger.Error("Ledger aggregate incomplete (non-fatal)", w.fields(logger.Fields{
		logger.FieldEvent: "ledger_window_truncated",
		"fetched":         len(all),
		"total":           total,
		"maxPages":        ledgerMaxPages,
	}))
	return nil, false
}

// unusableTotal reports (and logs) a data.total that cannot bound paging: a
// negative one, or a zero one although rows were read. Either would
// satisfy fetched >= total at once and pass a partial read off as complete.
func (w ledgerWindow) unusableTotal(page int, p ledgerPage, fetched int) bool {
	var reason string
	switch {
	case p.Total < 0:
		reason = "total_negative"
	case p.Total == 0 && fetched+len(p.List) > 0:
		reason = "total_zero_with_rows"
	default:
		return false
	}
	w.logTotalAnomaly(true, reason, page, p, fetched)
	return true
}

// logTotalAnomaly records a page whose data.total disagrees with its rows;
// fetched counts the rows read across the window so far.
// Realtest confirmed data.total tracks the row count, so an anomaly that means
// rows went missing fails the window (logged as error); one that loses no rows
// (over-delivery, a total drifting to another positive value) is only a warning.
func (w ledgerWindow) logTotalAnomaly(fails bool, reason string, page int, p ledgerPage, fetched int) {
	log := logger.Warn
	if fails {
		log = logger.Error
	}
	log("Ledger total inconsistent with rows", w.fields(logger.Fields{
		logger.FieldEvent: "ledger_total_anomaly",
		"reason":          reason,
		"page":            page,
		"rows":            len(p.List),
		"fetched":         fetched,
		"total":           p.Total,
	}))
}

// fetchPageWithRetry retries a transiently failed page fetch (transport
// error or httpclient.TransientStatus) once after ledgerRetryDelay, so a single
// blip does not fail the weekly check or the all-or-nothing aggregation.
// Permanent failures (other statuses, redirects, unparseable bodies, bodies
// without data.total or data.list) fail without a retry.
func (w ledgerWindow) fetchPageWithRetry(client *httpclient.Client, page int) (p ledgerPage, ok bool) {
	httpclient.Retry([]time.Duration{ledgerRetryDelay}, ledgerSleep, func(_ int, final bool) (bool, time.Duration) {
		var transient bool
		p, ok, transient = w.fetchPage(client, page, !final)
		return !ok && transient, 0
	})
	return p, ok
}

// fetchPage fetches one page of the window. Returns ok=false on any
// network/parse error, redirect, non-200 status, or body without data.total or
// data.list; transient reports whether the failure is worth retrying. A transient failure
// with willRetry set is logged as a warning (ledger_retry_attempt); every other
// failure as an error.
func (w ledgerWindow) fetchPage(client *httpclient.Client, page int, willRetry bool) (p ledgerPage, ok, transient bool) {
	logFailure := func(transient bool, fields logger.Fields) {
		fields = w.fields(fields)
		fields["page"] = page
		if transient && willRetry {
			fields[logger.FieldEvent] = "ledger_retry_attempt"
			logger.Warn("Ledger page fetch failed, retrying", fields)
		} else {
			fields[logger.FieldEvent] = "ledger_page_fetch_failed"
			logger.Error("Ledger page fetch failed (non-fatal)", fields)
		}
	}

	resp, err := w.requestPage(client, page)
	if err != nil {
		logFailure(true, logger.Fields{logger.FieldError: err.Error()})
		return ledgerPage{}, false, true
	}
	if resp.Status != 200 {
		fields := logger.Fields{logger.FieldStatus: resp.Status}
		if location := resp.Header.Get("Location"); location != "" {
			// A redirect usually means an expired session. Run logs are public, so
			// drop the parts that can hold a session or account value.
			if i := strings.IndexAny(location, ";?#"); i >= 0 {
				location = location[:i]
			}
			fields["location"] = location
		}
		transient = httpclient.TransientStatus(resp.Status)
		logFailure(transient, fields)
		return ledgerPage{}, false, transient
	}
	var data ledgerResponse
	if err := resp.JSON(&data); err != nil {
		logFailure(false, logger.Fields{logger.FieldError: err.Error()})
		return ledgerPage{}, false, false
	}
	// An error envelope can also contain an empty list. The observed
	// successful ledger response has a null resultCode.
	if w.beforePurchase && len(data.ResultCode) != 0 && string(data.ResultCode) != "null" {
		logFailure(false, logger.Fields{logger.FieldError: "unexpected ledger result code"})
		return ledgerPage{}, false, false
	}
	p, ok = data.page()
	if !ok {
		logFailure(false, logger.Fields{logger.FieldError: "response has no data.total or data.list"})
		return ledgerPage{}, false, false
	}
	if slices.Contains(p.List, nil) {
		logFailure(false, logger.Fields{logger.FieldError: "response has a null ledger row"})
		return ledgerPage{}, false, false
	}
	return p, true, false
}
