package dhlottery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/datekst"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

func ledgerFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "selectMyLotteryledger-response.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parseTime(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func checkClient(resp testutil.StubResponse) (*httpclient.Client, *testutil.StubDoer) {
	stub := &testutil.StubDoer{Handler: testutil.Sequence(resp)}
	return httpclient.NewWithDoer(stub), stub
}

// extractWins keeps only rows with a positive win amount (ltWnAmt > 0). Lost
// rows (ltWnAmt == 0) and undrawn rows (ltWnAmt == null) are ignored.
func TestExtractWins(t *testing.T) {
	var data ledgerResponse
	if err := json.Unmarshal([]byte(ledgerFixture(t)), &data); err != nil {
		t.Fatal(err)
	}
	wins, ok := extractWins(data.Data.List, "2026-05-01", "2026-05-31")
	if !ok || len(wins) != 3 {
		t.Fatalf("expected 3 wins, got %d: %+v", len(wins), wins)
	}

	// rowId 3: 로또 5등 5,000원
	if wins[0].RoundNumber != 1224 || wins[0].Rank != 5 || wins[0].PrizeAmount != 5000 || wins[0].Product != "로또6/45" {
		t.Errorf("wins[0] = %+v", wins[0])
	}
	// rowId 5: 연금 2등 1,000,000원
	if wins[1].RoundNumber != 316 || wins[1].Rank != 2 || wins[1].PrizeAmount != 1000000 || wins[1].Product != "연금복권720+" {
		t.Errorf("wins[1] = %+v", wins[1])
	}
	// rowId 6: 로또 1등 2,000,000,000원
	if wins[2].RoundNumber != 1223 || wins[2].Rank != 1 || wins[2].PrizeAmount != 2000000000 || wins[2].Product != "로또6/45" {
		t.Errorf("wins[2] = %+v", wins[2])
	}
}

func TestExtractWinsEmpty(t *testing.T) {
	if got, ok := extractWins(nil, "2026-05-01", "2026-05-31"); !ok || len(got) != 0 {
		t.Errorf("extractWins(nil) = %+v", got)
	}
	// Only lost / undrawn rows -> no wins.
	var rows []*ledgerRow
	if err := json.Unmarshal([]byte(`[{"ltEpsd":100,"ltWnAmt":0},{"ltEpsd":101,"ltWnAmt":null}]`), &rows); err != nil {
		t.Fatal(err)
	}
	if got, ok := extractWins(rows, "2026-05-01", "2026-05-31"); !ok || len(got) != 0 {
		t.Errorf("expected no wins, got %+v", got)
	}
}

// A winning row without a rank is still a win, with rank 0.
func TestExtractWinsWithoutRank(t *testing.T) {
	var rows []*ledgerRow
	if err := json.Unmarshal([]byte(`[{"ltEpsd":100,"ltWnAmt":5000,"wnRnk":null,"epsdRflDt":"2026-05-16"}]`), &rows); err != nil {
		t.Fatal(err)
	}
	got, ok := extractWins(rows, "2026-05-01", "2026-05-31")
	want := []WinningResult{{RoundNumber: 100, PrizeAmount: 5000}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("extractWins = %+v, want %+v", got, want)
	}
}

func assertLedgerRequest(t *testing.T, req testutil.RecordedRequest) {
	t.Helper()
	u, err := url.Parse(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodGet || u.Scheme != "https" || u.Host != "www.dhlottery.co.kr" || u.Path != "/mypage/selectMyLotteryledger.do" {
		t.Errorf("unexpected ledger request: %s %s", req.Method, req.URL)
	}
	q := u.Query()
	for _, key := range []string{"sort", "ltGdsCd", "winResult", "lramSmam"} {
		if values := q[key]; len(values) != 1 || values[0] != "" {
			t.Errorf("expected one empty %s filter in %s", key, req.URL)
		}
	}
	assertSiteJSONHeaders(t, req, "https://www.dhlottery.co.kr/mypage/mylotteryledger")
}

func TestCheckWinningURLParams(t *testing.T) {
	client, stub := checkClient(testutil.StubResponse{Status: 200, Body: ledgerFixture(t)})
	checkWinning(client, parseTime(t, "2025-12-15T10:00:00+09:00"))

	if len(stub.Requests) != 1 {
		t.Fatalf("expected 1 request, got %d", len(stub.Requests))
	}
	u := stub.Requests[0].URL
	// Previous week of Mon 2025-12-15 KST starts Dec 8. Include 35 days of earlier orders.
	for _, want := range []string{
		"selectMyLotteryledger.do",
		"srchStrDt=20251103",
		"srchEndDt=20251214",
		"pageNum=1",
		"recordCountPerPage=50",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("URL missing %q: %s", want, u)
		}
	}
	assertLedgerRequest(t, stub.Requests[0])
}

func TestCheckWinningReturnsWins(t *testing.T) {
	client, _ := checkClient(testutil.StubResponse{Status: 200, Body: ledgerFixture(t)})
	results, ok := checkWinning(client, parseTime(t, "2026-05-18T10:00:00+09:00"))
	if !ok || len(results) != 1 || results[0].RoundNumber != 1224 {
		t.Fatalf("expected only the May 16 lotto win, got %+v", results)
	}
}

func TestCheckWinningPensionDrawWeek(t *testing.T) {
	stub := &testutil.StubDoer{Handler: func(call int, req testutil.RecordedRequest) (testutil.StubResponse, error) {
		u, err := url.Parse(req.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if q.Get("srchStrDt") > "20260514" || q.Get("srchEndDt") < "20260514" {
			return testutil.JSON(`{"data":{"total":0,"list":[]}}`), nil
		}
		amount := "1000000"
		if call == 0 {
			amount = "null"
		}
		return testutil.JSON(`{"data":{"total":1,"list":[{"ltGdsCd":"LP72","ltEpsd":316,"epsdRflDt":"2026-05-21","ltWnAmt":` + amount + `}]}}`), nil
	}}
	client := httpclient.NewWithDoer(stub)
	monday := parseTime(t, "2026-05-18T10:00:00+09:00")
	for i, want := range []int{0, 1, 0} {
		got, ok := checkWinning(client, monday.AddDate(0, 0, 7*i))
		if !ok || len(got) != want || (want == 1 && (got[0].RoundNumber != 316 || got[0].PrizeAmount != 1000000)) {
			t.Errorf("week %d: expected %d pension wins, got %+v", i, want, got)
		}
	}
}

func TestCheckWinningCompactDrawDate(t *testing.T) {
	client, _ := checkClient(testutil.JSON(`{"data":{"total":2,"list":[
		{"epsdRflDt":"20260521","ltWnAmt":5000},
		{"epsdRflDt":"20260517","ltWnAmt":1000}
	]}}`))
	got, ok := checkWinning(client, parseTime(t, "2026-05-25T10:00:00+09:00"))
	if !ok || len(got) != 1 || got[0].PrizeAmount != 5000 {
		t.Fatalf("expected only the May 21 win, got %+v, ok=%v", got, ok)
	}
}

func TestCheckWinningPages(t *testing.T) {
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.JSON(`{"data":{"total":2,"list":[{"epsdRflDt":"2026-05-18","ltWnAmt":5000}]}}`),
		testutil.JSON(`{"data":{"total":2,"list":[{"epsdRflDt":"2026-05-24","ltWnAmt":1000}]}}`),
	)}
	got, ok := checkWinning(httpclient.NewWithDoer(stub), parseTime(t, "2026-05-25T10:00:00+09:00"))
	if !ok || len(got) != 2 || len(stub.Requests) != 2 || !strings.Contains(stub.Requests[1].URL, "pageNum=2") {
		t.Fatalf("expected both boundary draws across two pages, got %+v", got)
	}
}

func TestCheckWinningNoWin(t *testing.T) {
	body := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","ltGdsNm":"로또6/45","ltEpsd":1225,"ltWnResult":"낙첨","ltWnAmt":0,"wnRnk":null}]}}`
	client, _ := checkClient(testutil.StubResponse{Status: 200, Body: body})
	results, ok := checkWinning(client, parseTime(t, "2025-12-15T10:00:00+09:00"))
	if !ok || len(results) != 0 {
		t.Errorf("expected a successful check without wins, got %+v", results)
	}
}

// The body is the live shape of an empty ledger (docs/endpoints.md).
func TestCheckWinningEmptyList(t *testing.T) {
	client, _ := checkClient(testutil.JSON(`{"resultCode":null,"resultMessage":null,"data":{"total":0,"list":[]}}`))
	if results, ok := checkWinning(client, parseTime(t, "2025-12-15T10:00:00+09:00")); !ok || len(results) != 0 {
		t.Errorf("expected a successful empty check, got %+v, ok=%v", results, ok)
	}
}

func TestCheckWinningFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		responses []testutil.StubResponse
		requests  int
	}{
		"misplaced dash":    {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":1,"list":[{"epsdRflDt":"2025-1-210","ltWnAmt":5000}]}}`)}, 1},
		"slash":             {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":1,"list":[{"epsdRflDt":"2025/12/10","ltWnAmt":5000}]}}`)}, 1},
		"missing draw date": {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":1,"list":[{"ltWnAmt":5000}]}}`)}, 1},
		"invalid draw date after a win": {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":2,"list":[
			{"epsdRflDt":"2025-12-10","ltWnAmt":5000},
			{"epsdRflDt":"2025-12-32","ltWnAmt":1000}
		]}}`)}, 1},
		"transient status twice": {[]testutil.StubResponse{{Status: 503}}, 2},
		"permanent status":       {[]testutil.StubResponse{{Status: 404}}, 1},
		"unparseable body":       {[]testutil.StubResponse{{Status: 200, Body: "<html>not json</html>"}}, 1},
		"no data":                {[]testutil.StubResponse{testutil.JSON(`{}`)}, 1},
		"null data":              {[]testutil.StubResponse{testutil.JSON(`{"data":null}`)}, 1},
		"empty data":             {[]testutil.StubResponse{testutil.JSON(`{"data":{}}`)}, 1},
		"no list":                {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":0}}`)}, 1},
		"null row":               {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":2,"list":[{"epsdRflDt":"2025-12-10","ltWnAmt":5000},null]}}`)}, 1},
		"null list":              {[]testutil.StubResponse{testutil.JSON(`{"data":{"total":0,"list":null}}`)}, 1},
		"no total":               {[]testutil.StubResponse{testutil.JSON(`{"data":{"list":[]}}`)}, 1},
		"no total with rows":     {[]testutil.StubResponse{testutil.JSON(`{"data":{"list":[{"epsdRflDt":"2025-12-10","ltWnAmt":5000}]}}`)}, 1},
		"no total on later page": {[]testutil.StubResponse{
			testutil.JSON(`{"data":{"total":2,"list":[{"epsdRflDt":"2025-12-10","ltWnAmt":5000}]}}`),
			testutil.JSON(`{"data":{"list":[]}}`),
		}, 2},
		"redirect": {[]testutil.StubResponse{{
			Status: 302,
			Header: http.Header{"Location": {"https://www.dhlottery.co.kr/errorPage"}},
		}}, 1},
		"empty page before total": {[]testutil.StubResponse{
			testutil.JSON(`{"data":{"total":2,"list":[{"epsdRflDt":"2025-12-10","ltWnAmt":5000}]}}`),
			testutil.JSON(`{"data":{"total":2,"list":[]}}`),
		}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			noLedgerSleep(t)
			logs := testutil.CaptureLogs(t)
			stub := &testutil.StubDoer{Handler: testutil.Sequence(tc.responses...)}
			results, ok := checkWinning(httpclient.NewWithDoer(stub), parseTime(t, "2025-12-15T10:00:00+09:00"))
			if ok || len(results) != 0 {
				t.Errorf("expected a failed check, got %+v, ok=%v", results, ok)
			}
			if len(stub.Requests) != tc.requests {
				t.Errorf("requests = %d, want %d", len(stub.Requests), tc.requests)
			}
			if logEvents(t, logs)["winning_check_failed"] != "error" {
				t.Errorf("missing winning_check_failed error; logs: %s", logs.String())
			}
		})
	}
}

// A negative data.total, or a zero one once rows were read, is
// unusable for paging, so the check fails instead of reporting a partial amount.
func TestCheckWinningBadTotalFails(t *testing.T) {
	const row = `{"epsdRflDt":"2025-12-10","ltWnAmt":5000}`
	page1 := testutil.JSON(`{"data":{"total":2,"list":[` + row + `]}}`)
	for name, responses := range map[string][]testutil.StubResponse{
		"total zero":                {testutil.JSON(`{"data":{"total":0,"list":[` + row + `]}}`)},
		"total zero on later page":  {page1, testutil.JSON(`{"data":{"total":0,"list":[` + row + `]}}`)},
		"total zero, no later rows": {page1, testutil.JSON(`{"data":{"total":0,"list":[]}}`)},
		"negative total":            {testutil.JSON(`{"data":{"total":-1,"list":[` + row + `]}}`)},
		"negative total, no rows":   {testutil.JSON(`{"data":{"total":-1,"list":[]}}`)},
		"negative total later":      {page1, testutil.JSON(`{"data":{"total":-1,"list":[]}}`)},
	} {
		t.Run(name, func(t *testing.T) {
			logs := testutil.CaptureLogs(t)
			stub := &testutil.StubDoer{Handler: testutil.Sequence(responses...)}
			results, ok := checkWinning(httpclient.NewWithDoer(stub), parseTime(t, "2025-12-15T10:00:00+09:00"))
			if ok || len(results) != 0 {
				t.Errorf("expected a failed check, got %+v, ok=%v", results, ok)
			}
			if len(stub.Requests) != len(responses) {
				t.Errorf("requests = %d, want %d", len(stub.Requests), len(responses))
			}
			events := logEvents(t, logs)
			if events["ledger_total_anomaly"] != "error" || events["winning_check_failed"] != "error" {
				t.Errorf("want ledger_total_anomaly and winning_check_failed errors; logs: %s", logs.String())
			}
		})
	}
}

func TestCheckWinningRetriesTransientFailure(t *testing.T) {
	slept := noLedgerSleep(t)
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.StubResponse{Status: 503},
		testutil.JSON(`{"data":{"total":1,"list":[{"epsdRflDt":"2025-12-10","ltWnAmt":5000}]}}`),
	)}
	results, ok := checkWinning(httpclient.NewWithDoer(stub), parseTime(t, "2025-12-15T10:00:00+09:00"))
	if !ok || len(results) != 1 || results[0].PrizeAmount != 5000 {
		t.Errorf("expected the win after one retry, got %+v, ok=%v", results, ok)
	}
	if len(stub.Requests) != 2 || len(*slept) != 1 || (*slept)[0] != ledgerRetryDelay {
		t.Errorf("requests = %d, sleeps = %v; want one retry after %v", len(stub.Requests), *slept, ledgerRetryDelay)
	}
}

func TestResolveLedgerStartDate(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"", "20200101"},
		{"20210303", "20210303"},
		{"invalid", "invalid"},
	} {
		t.Setenv("LEDGER_START_DATE", tc.value)
		if got := LedgerStartDate(); got != tc.want {
			t.Errorf("LedgerStartDate with %q = %q, want %q", tc.value, got, tc.want)
		}
	}
}

// Keep single-request tests entirely after the settled cutoff.
const aggRecentStart = "20260601"

func aggNow(t *testing.T) time.Time { return parseTime(t, "2026-06-08T10:00:00+09:00") }

// noLedgerSleep stubs the ledger retry backoff and returns the recorded delays.
func noLedgerSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var slept []time.Duration
	orig := ledgerSleep
	ledgerSleep = func(d time.Duration) { slept = append(slept, d) }
	t.Cleanup(func() { ledgerSleep = orig })
	return &slept
}

func TestAggregateLedgerFixture(t *testing.T) {
	client, stub := checkClient(testutil.StubResponse{Status: 200, Body: ledgerFixture(t)})
	s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil)
	if !ok {
		t.Fatal("expected ok=true on a successful fetch")
	}

	// 6 rows: prchsQty 5+5+1+1+1+1 = 14 units × 1000 = 14,000.
	if s.CumulativePurchase != 14000 {
		t.Errorf("CumulativePurchase = %d, want 14000", s.CumulativePurchase)
	}
	// wins: 5,000 + 1,000,000 + 2,000,000,000 = 2,001,005,000.
	if s.CumulativeWinning != 2001005000 {
		t.Errorf("CumulativeWinning = %d, want 2001005000", s.CumulativeWinning)
	}
	if len(stub.Requests) != 1 {
		t.Fatalf("expected 1 request (single window, one page), got %d", len(stub.Requests))
	}
	assertLedgerRequest(t, stub.Requests[0])
	u := stub.Requests[0].URL
	for _, want := range []string{"srchStrDt=" + aggRecentStart, "srchEndDt=20260608", "pageNum=1", "recordCountPerPage=100"} {
		if !strings.Contains(u, want) {
			t.Errorf("URL missing %q: %s", want, u)
		}
	}
}

func TestAggregateLedgerPaging(t *testing.T) {
	page1 := `{"data":{"total":3,"list":[{"ltGdsCd":"LO40","prchsQty":5,"ltWnAmt":null},{"ltGdsCd":"LO40","prchsQty":1,"ltWnAmt":5000}]}}`
	page2 := `{"data":{"total":3,"list":[{"ltGdsCd":"LP72","prchsQty":1,"ltWnAmt":1000000}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.StubResponse{Status: 200, Body: page1},
		testutil.StubResponse{Status: 200, Body: page2},
	)}
	client := httpclient.NewWithDoer(stub)

	s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil)
	if !ok {
		t.Fatal("expected ok=true")
	}

	if len(stub.Requests) != 2 {
		t.Fatalf("expected 2 requests (one window, two pages), got %d", len(stub.Requests))
	}
	if !strings.Contains(stub.Requests[0].URL, "pageNum=1") || !strings.Contains(stub.Requests[1].URL, "pageNum=2") {
		t.Errorf("page sequence = %q, %q", stub.Requests[0].URL, stub.Requests[1].URL)
	}
	if s.CumulativePurchase != 7000 { // (5+1+1)×1000
		t.Errorf("CumulativePurchase = %d, want 7000", s.CumulativePurchase)
	}
	if s.CumulativeWinning != 1005000 { // 5000 + 1,000,000
		t.Errorf("CumulativeWinning = %d, want 1005000", s.CumulativeWinning)
	}
}

// A span longer than ledgerWindowDays is walked in contiguous, non-overlapping
// windows (newest first), ending today and bottoming out at startDate. Each
// window here returns one 1000-purchase row, so the total equals the window
// count.
func TestAggregateLedgerChunksContiguous(t *testing.T) {
	body := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":1,"ltWnAmt":0}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(testutil.StubResponse{Status: 200, Body: body})}
	client := httpclient.NewWithDoer(stub)

	const start = "2025-12-01" // > ledgerWindowDays before now → multiple windows
	purchase, _, ok := sumRange(client, start, "2026-06-08", 0, 0)
	if !ok {
		t.Fatal("expected ok=true")
	}

	n := len(stub.Requests)
	if n < 2 {
		t.Fatalf("expected ≥2 windows for a >90d span, got %d", n)
	}
	if purchase != n*1000 {
		t.Errorf("CumulativePurchase = %d, want %d (one row per window)", purchase, n*1000)
	}

	windows := make([][2]string, n)
	for i, req := range stub.Requests {
		u, err := url.Parse(req.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		windows[i] = [2]string{q.Get("srchStrDt"), q.Get("srchEndDt")}
	}
	if windows[0][1] != "20260608" {
		t.Errorf("first window end = %s, want 20260608 (today)", windows[0][1])
	}
	for i := 1; i < n; i++ {
		prevStart, err := datekst.ParseYmd(windows[i-1][0])
		if err != nil {
			t.Fatal(err)
		}
		wantEnd := compactYmd(datekst.AddDaysToYmd(prevStart, -1))
		if windows[i][1] != wantEnd {
			t.Errorf("window %d end = %s, want %s (contiguous, no overlap)", i, windows[i][1], wantEnd)
		}
	}
	if last := windows[n-1][0]; last != "20251201" {
		t.Errorf("last window start = %s, want 20251201 (clamped to startDate)", last)
	}
}

func TestAggregateLedgerEmpty(t *testing.T) {
	client, stub := checkClient(testutil.JSON(`{"resultCode":null,"resultMessage":null,"data":{"total":0,"list":[]}}`))
	s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil)
	if !ok {
		t.Fatal("expected ok=true on an empty-but-successful fetch")
	}
	if s.CumulativePurchase != 0 || s.CumulativeWinning != 0 {
		t.Errorf("summary = %+v, want zero", s)
	}
	if len(stub.Requests) != 1 {
		t.Errorf("expected 1 request, got %d", len(stub.Requests))
	}
}

func TestAggregateLedgerFetchFailure(t *testing.T) {
	noLedgerSleep(t)
	client, _ := checkClient(testutil.StubResponse{Status: 500, Body: "error"})
	if s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) on fetch failure, got (%+v, %v)", s, ok)
	}
}

func TestAggregateLedgerRedirect(t *testing.T) {
	noLedgerSleep(t)
	client, _ := checkClient(testutil.StubResponse{
		Status: 302,
		Header: http.Header{"Location": {"https://www.dhlottery.co.kr/errorPage"}},
	})
	if s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) on redirect, got (%+v, %v)", s, ok)
	}
}

func TestAggregateLedgerParseFailure(t *testing.T) {
	noLedgerSleep(t)
	client, _ := checkClient(testutil.StubResponse{Status: 200, Body: "<html>not json</html>"})
	if s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) on parse failure, got (%+v, %v)", s, ok)
	}
}

// A failure on a later page discards the whole aggregation (all-or-nothing):
// page 1 succeeds, page 2 returns 500 on both the attempt and its retry, so the
// result is (zero, false).
func TestAggregateLedgerMidPageFailure(t *testing.T) {
	noLedgerSleep(t)
	page1 := `{"data":{"total":3,"list":[{"ltGdsCd":"LO40","prchsQty":5,"ltWnAmt":5000},{"ltGdsCd":"LO40","prchsQty":1,"ltWnAmt":null}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.StubResponse{Status: 200, Body: page1},
		testutil.StubResponse{Status: 500, Body: "error"},
	)}
	client := httpclient.NewWithDoer(stub)

	s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil)
	if ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) when a later page fails, got (%+v, %v)", s, ok)
	}
	if len(stub.Requests) != 3 {
		t.Errorf("expected 3 requests (page 1, page 2 + retry) before bailing, got %d", len(stub.Requests))
	}
}

// All-or-nothing across windows: window 1 succeeds, window 2's fetch fails
// (attempt and retry), so the whole walk returns (zero, false) — the partial
// window-1 sum is discarded.
func TestAggregateLedgerMidWindowFailure(t *testing.T) {
	noLedgerSleep(t)
	win1 := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":5,"ltWnAmt":5000}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.StubResponse{Status: 200, Body: win1},    // window 1, page 1
		testutil.StubResponse{Status: 500, Body: "error"}, // window 2, page 1 → fail
	)}
	client := httpclient.NewWithDoer(stub)

	s, _, ok := aggregateLedgerIncremental(client, "20251201", aggNow(t), nil) // >90d span → ≥2 windows
	if ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) when a later window fails, got (%+v, %v)", s, ok)
	}
	if len(stub.Requests) != 3 {
		t.Errorf("expected 3 requests (window 1 ok, window 2 fails + retry), got %d", len(stub.Requests))
	}
}

// Pin the 90-day window independently of the production constant.
func TestAggregateLedgerWindowSizeBoundary(t *testing.T) {
	body := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":1,"ltWnAmt":0}]}}`

	for _, tc := range []struct {
		name     string
		start    string
		wantReqs int
	}{
		{"90 days inclusive", "2026-03-11", 1},
		{"91 days inclusive", "2026-03-10", 2},
	} {
		stub := &testutil.StubDoer{Handler: testutil.Sequence(testutil.StubResponse{Status: 200, Body: body})}
		client := httpclient.NewWithDoer(stub)
		if _, _, ok := sumRange(client, tc.start, "2026-06-08", 0, 0); !ok {
			t.Fatalf("%s: ok=false", tc.name)
		}
		if len(stub.Requests) != tc.wantReqs {
			t.Errorf("%s (start=%s): requests = %d, want %d", tc.name, tc.start, len(stub.Requests), tc.wantReqs)
		}
	}
}

// A start older than the maxWindows backstop reports failure rather than a
// silently-partial total.
func TestAggregateLedgerBackstopExhausted(t *testing.T) {
	body := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":1,"ltWnAmt":0}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(testutil.StubResponse{Status: 200, Body: body})}
	client := httpclient.NewWithDoer(stub)

	if s, _, ok := aggregateLedgerIncremental(client, "19000101", aggNow(t), nil); ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) on backstop exhaustion, got (%+v, %v)", s, ok)
	}
}

// A single transient page failure is absorbed by one retry after a backoff;
// the aggregation still completes with the full total.
func TestAggregateLedgerTransientFailureRetried(t *testing.T) {
	slept := noLedgerSleep(t)
	body := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":5,"ltWnAmt":5000}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.StubResponse{Status: 500, Body: "error"},
		testutil.StubResponse{Status: 200, Body: body},
	)}
	client := httpclient.NewWithDoer(stub)

	s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil)
	if !ok {
		t.Fatal("expected ok=true after a successful retry")
	}
	if s.CumulativePurchase != 5000 || s.CumulativeWinning != 5000 {
		t.Errorf("summary = %+v, want purchase 5000 / winning 5000", s)
	}
	if len(stub.Requests) != 2 {
		t.Errorf("expected 2 requests (fail + retry), got %d", len(stub.Requests))
	}
	if stub.Requests[0].URL != stub.Requests[1].URL {
		t.Errorf("retry URL differs: %q vs %q", stub.Requests[0].URL, stub.Requests[1].URL)
	}
	if len(*slept) != 1 || (*slept)[0] != ledgerRetryDelay {
		t.Errorf("slept = %v, want one %v backoff", *slept, ledgerRetryDelay)
	}
}

// Two consecutive failures on the same page exhaust the single retry and fail
// the whole aggregation (all-or-nothing preserved).
func TestAggregateLedgerRetryExhausted(t *testing.T) {
	noLedgerSleep(t)
	client, stub := checkClient(testutil.StubResponse{Status: 500, Body: "error"})
	if s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) after retry exhausted, got (%+v, %v)", s, ok)
	}
	if len(stub.Requests) != 2 {
		t.Errorf("expected exactly 2 requests (attempt + one retry), got %d", len(stub.Requests))
	}
}

// logEvents returns the level of each logged line keyed by its event field.
func logEvents(t *testing.T, logs *testutil.Logs) map[string]string {
	t.Helper()
	events := map[string]string{}
	for _, entry := range logs.Entries(t) {
		event, _ := entry[logger.FieldEvent].(string)
		events[event], _ = entry["level"].(string)
	}
	return events
}

// assertLoggedWindow checks that every logged ledger failure names the window as
// it was requested (YYYYMMDD).
func assertLoggedWindow(t *testing.T, logs *testutil.Logs) {
	t.Helper()
	entries := logs.Entries(t)
	if len(entries) == 0 {
		t.Error("nothing was logged")
	}
	for _, entry := range entries {
		if entry["srchStrDt"] != aggRecentStart || entry["srchEndDt"] != "20260608" {
			t.Errorf("log lacks the requested window: %v", entry)
		}
	}
}

// A retried first failure is a warning, not an error: only the final failure
// is reported at error level.
func TestAggregateLedgerRetryAttemptLoggedAsWarn(t *testing.T) {
	noLedgerSleep(t)
	logs := testutil.CaptureLogs(t)
	body := `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`
	stub := &testutil.StubDoer{Handler: testutil.Sequence(
		testutil.StubResponse{Status: 503, Body: "busy"},
		testutil.StubResponse{Status: 200, Body: body},
	)}
	if _, _, ok := aggregateLedgerIncremental(httpclient.NewWithDoer(stub), aggRecentStart, aggNow(t), nil); !ok {
		t.Fatal("expected ok=true after a successful retry")
	}
	events := logEvents(t, logs)
	if events["ledger_retry_attempt"] != "warn" {
		t.Errorf("events = %v, want ledger_retry_attempt at warn", events)
	}
	for ev, level := range events {
		if level == "error" {
			t.Errorf("unexpected error-level log %q after a recovered retry", ev)
		}
	}
}

// A transient failure that also fails on retry warns once, then reports the
// final failure at error level.
func TestAggregateLedgerRetryFailureLogLevels(t *testing.T) {
	noLedgerSleep(t)
	logs := testutil.CaptureLogs(t)
	client, _ := checkClient(testutil.StubResponse{Status: 503, Body: "busy"})
	if _, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok {
		t.Fatal("expected ok=false after retry exhausted")
	}
	events := logEvents(t, logs)
	if events["ledger_retry_attempt"] != "warn" || events["ledger_page_fetch_failed"] != "error" {
		t.Errorf("events = %v, want ledger_retry_attempt=warn and ledger_page_fetch_failed=error", events)
	}
	assertLoggedWindow(t, logs)
}

// Transport errors are transient: retried once.
func TestAggregateLedgerTransportErrorRetried(t *testing.T) {
	noLedgerSleep(t)
	stub := &testutil.StubDoer{Handler: func(n int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
		if n == 0 {
			return testutil.StubResponse{}, errors.New("connection reset")
		}
		return testutil.StubResponse{Status: 200, Body: `{"data":{"total":0,"list":[]}}`}, nil
	}}
	if _, _, ok := aggregateLedgerIncremental(httpclient.NewWithDoer(stub), aggRecentStart, aggNow(t), nil); !ok {
		t.Fatal("expected ok=true after retrying a transport error")
	}
	if len(stub.Requests) != 2 {
		t.Errorf("expected 2 requests (error + retry), got %d", len(stub.Requests))
	}
}

// Permanent failures (non-transient status, redirect, unparseable body, no
// data object) fail immediately without a wasted retry.
func TestAggregateLedgerPermanentFailureNotRetried(t *testing.T) {
	cases := map[string]testutil.StubResponse{
		"404":                {Status: 404, Body: "not found"},
		"redirect":           {Status: 302, Header: http.Header{"Location": {"/login"}}},
		"bad json":           {Status: 200, Body: "<html>maintenance</html>"},
		"no data":            {Status: 200, Body: `{}`},
		"null data":          {Status: 200, Body: `{"data":null}`},
		"empty data":         {Status: 200, Body: `{"data":{}}`},
		"no list":            {Status: 200, Body: `{"data":{"total":0}}`},
		"null list":          {Status: 200, Body: `{"data":{"total":0,"list":null}}`},
		"no total":           {Status: 200, Body: `{"data":{"list":[]}}`},
		"no total with rows": {Status: 200, Body: `{"data":{"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
	}
	for name, resp := range cases {
		t.Run(name, func(t *testing.T) {
			slept := noLedgerSleep(t)
			logs := testutil.CaptureLogs(t)
			client, stub := checkClient(resp)
			if s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
				t.Errorf("expected (zero, false), got (%+v, %v)", s, ok)
			}
			if len(stub.Requests) != 1 || len(*slept) != 0 {
				t.Errorf("requests=%d slept=%v, want 1 request and no backoff", len(stub.Requests), *slept)
			}
			if _, retried := logEvents(t, logs)["ledger_retry_attempt"]; retried {
				t.Error("permanent failure logged a retry attempt")
			}
		})
	}
}

// Responses whose data.total contradicts the rows read so far fail the window
// (realtest confirmed data.total tracks the row count, so these mean a short or
// garbled read) and log ledger_total_anomaly at error level.
func TestAggregateLedgerTotalAnomalyFails(t *testing.T) {
	cases := map[string]func(int, testutil.RecordedRequest) (testutil.StubResponse, error){
		"total zero with rows": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":0,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
		),
		"empty page before total": func(n int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
			if n == 0 {
				return testutil.StubResponse{Status: 200, Body: `{"data":{"total":150,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`}, nil
			}
			return testutil.StubResponse{Status: 200, Body: `{"data":{"total":150,"list":[]}}`}, nil
		},
		"empty first page with total": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":3,"list":[]}}`},
		),
		"later page total zero without rows": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":0,"list":[]}}`},
		),
		"later page total zero with rows": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":0,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
		),
		"negative total with rows": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":-1,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
		),
		"negative total without rows": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":-1,"list":[]}}`},
		),
		"later page negative total": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`},
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":-1,"list":[]}}`},
		),
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			logs := testutil.CaptureLogs(t)
			stub := &testutil.StubDoer{Handler: handler}
			if s, _, ok := aggregateLedgerIncremental(httpclient.NewWithDoer(stub), aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
				t.Errorf("expected (zero, false), got (%+v, %v)", s, ok)
			}
			if logEvents(t, logs)["ledger_total_anomaly"] != "error" {
				t.Errorf("missing ledger_total_anomaly error; logs: %s", logs.String())
			}
		})
	}
}

// A settled window cut short by a zero or negative data.total on a later page
// must not produce a checkpoint: its partial sum would be frozen in for later
// runs. Only the first window is short, so a scan that accepts it would succeed.
func TestAggregateLedgerLaterBadTotalNoCheckpoint(t *testing.T) {
	for _, total := range []string{"0", "-1"} {
		t.Run("total "+total, func(t *testing.T) {
			stub := &testutil.StubDoer{Handler: func(n int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
				switch n {
				case 0:
					return testutil.JSON(`{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`), nil
				case 1:
					return testutil.JSON(`{"data":{"total":` + total + `,"list":[]}}`), nil
				}
				return testutil.JSON(`{"data":{"total":0,"list":[]}}`), nil
			}}
			s, cp, ok := aggregateLedgerIncremental(httpclient.NewWithDoer(stub), "20260401", aggNow(t), nil)
			if ok || cp != nil || s != (LedgerSummary{}) {
				t.Errorf("expected (zero, nil, false), got (%+v, %+v, %v)", s, cp, ok)
			}
		})
	}
}

// Over-delivery and a data.total drifting to another positive value do not lose
// rows, so the window still completes; they only log a ledger_total_anomaly
// warning.
func TestAggregateLedgerTotalAnomalyWarns(t *testing.T) {
	cases := map[string]func(int, testutil.RecordedRequest) (testutil.StubResponse, error){
		"rows exceed total": testutil.Sequence(
			testutil.StubResponse{Status: 200, Body: `{"data":{"total":1,"list":[{"ltGdsCd":"LO40","prchsQty":3},{"ltGdsCd":"LO40","prchsQty":2}]}}`},
		),
		"total increased between pages": func(n int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
			if n == 0 {
				return testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":3}]}}`}, nil
			}
			return testutil.StubResponse{Status: 200, Body: `{"data":{"total":3,"list":[{"ltGdsCd":"LO40","prchsQty":1},{"ltGdsCd":"LO40","prchsQty":1}]}}`}, nil
		},
		// The empty page matches the latest total, not the stale page-1 one.
		"total decreased then empty page": func(n int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
			if n == 0 {
				return testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":5}]}}`}, nil
			}
			return testutil.StubResponse{Status: 200, Body: `{"data":{"total":1,"list":[]}}`}, nil
		},
		"total decreased mid-window": func(n int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
			switch n {
			case 0:
				return testutil.StubResponse{Status: 200, Body: `{"data":{"total":3,"list":[{"ltGdsCd":"LO40","prchsQty":2}]}}`}, nil
			case 1:
				return testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[{"ltGdsCd":"LO40","prchsQty":3}]}}`}, nil
			}
			return testutil.StubResponse{Status: 200, Body: `{"data":{"total":2,"list":[]}}`}, nil
		},
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			logs := testutil.CaptureLogs(t)
			stub := &testutil.StubDoer{Handler: handler}
			s, _, ok := aggregateLedgerIncremental(httpclient.NewWithDoer(stub), aggRecentStart, aggNow(t), nil)
			if !ok || s.CumulativePurchase != 5000 {
				t.Errorf("got (%+v, %v), want purchase 5000 and ok=true", s, ok)
			}
			if logEvents(t, logs)["ledger_total_anomaly"] != "warn" {
				t.Errorf("missing ledger_total_anomaly warn; logs: %s", logs.String())
			}
		})
	}
}

// A failed settlement is diagnosed from these entries, so every field is pinned:
// the window as requested, the page, and the counts at that point.
func TestLedgerLogFields(t *testing.T) {
	page := func(total, rows int) testutil.StubResponse {
		list := strings.TrimSuffix(strings.Repeat(`{"prchsQty":1},`, rows), ",")
		return testutil.JSON(fmt.Sprintf(`{"data":{"total":%d,"list":[%s]}}`, total, list))
	}
	const (
		window  = `"srchStrDt":"20260601","srchEndDt":"20260608"`
		anomaly = `"message":"Ledger total inconsistent with rows","event":"ledger_total_anomaly",` + window
	)
	for name, tc := range map[string]struct {
		responses []testutil.StubResponse
		want      []string
	}{
		"negative": {[]testutil.StubResponse{page(3, 2), page(-1, 1)}, []string{
			`{"level":"error","reason":"total_negative","page":2,"rows":1,"fetched":2,"total":-1,` + anomaly + `}`,
		}},
		"zero": {[]testutil.StubResponse{page(3, 2), page(0, 0)}, []string{
			`{"level":"error","reason":"total_zero_with_rows","page":2,"rows":0,"fetched":2,"total":0,` + anomaly + `}`,
		}},
		"too many": {[]testutil.StubResponse{page(3, 2), page(3, 2)}, []string{
			`{"level":"warn","reason":"rows_exceed_total","page":2,"rows":2,"fetched":4,"total":3,` + anomaly + `}`,
		}},
		"changed, then empty": {[]testutil.StubResponse{page(3, 2), page(4, 0)}, []string{
			`{"level":"warn","reason":"total_changed","page":2,"rows":0,"fetched":2,"total":4,` + anomaly + `}`,
			`{"level":"error","reason":"empty_page_before_total","page":2,"rows":0,"fetched":2,"total":4,` + anomaly + `}`,
		}},
		"truncated": {[]testutil.StubResponse{page(1000, 1)}, []string{
			`{"level":"error","message":"Ledger aggregate incomplete (non-fatal)","event":"ledger_window_truncated","fetched":200,"total":1000,"maxPages":200,` + window + `}`,
		}},
		"fetch": {[]testutil.StubResponse{page(3, 2), {Status: 503}, {Status: 302, Header: http.Header{"Location": {"/errorPage"}}}}, []string{
			`{"level":"warn","message":"Ledger page fetch failed, retrying","event":"ledger_retry_attempt","page":2,"status":503,` + window + `}`,
			`{"level":"error","message":"Ledger page fetch failed (non-fatal)","event":"ledger_page_fetch_failed","page":2,"status":302,"location":"/errorPage",` + window + `}`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			noLedgerSleep(t)
			logs := testutil.CaptureLogs(t)
			client := httpclient.NewWithDoer(&testutil.StubDoer{Handler: testutil.Sequence(tc.responses...)})
			fetchLedgerRows(client, "2026-06-01", "2026-06-08", 100)

			var want []map[string]any
			for _, line := range tc.want {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("%v: %s", err, line)
				}
				want = append(want, entry)
			}
			got := logs.Entries(t)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("logs = %v\nwant   %v", got, want)
			}
		})
	}
}

// A consistent response logs no anomaly.
func TestAggregateLedgerConsistentTotalNoAnomaly(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	client, _ := checkClient(testutil.StubResponse{Status: 200, Body: ledgerFixture(t)})
	if _, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); !ok {
		t.Fatal("expected ok=true")
	}
	if _, found := logEvents(t, logs)["ledger_total_anomaly"]; found {
		t.Errorf("unexpected anomaly log: %s", logs.String())
	}
}

// A server that keeps returning rows past maxPages while data.total claims
// more must not yield a silently-truncated total: the window reports failure.
func TestAggregateLedgerPageBackstopTruncated(t *testing.T) {
	body := `{"data":{"total":1000000,"list":[{"ltGdsCd":"LO40","prchsQty":1,"ltWnAmt":0}]}}`
	logs := testutil.CaptureLogs(t)
	client, stub := checkClient(testutil.StubResponse{Status: 200, Body: body})
	if s, _, ok := aggregateLedgerIncremental(client, aggRecentStart, aggNow(t), nil); ok || s != (LedgerSummary{}) {
		t.Errorf("expected (zero, false) on page-backstop truncation, got (%+v, %v)", s, ok)
	}
	assertLoggedWindow(t, logs)
	if len(stub.Requests) != ledgerMaxPages {
		t.Errorf("expected %d requests (page backstop), got %d", ledgerMaxPages, len(stub.Requests))
	}
}

// Run logs are public: an amount the ledger parser rejects must not be quoted.
func TestLedgerParseErrorHidesAmount(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	client, _ := checkClient(testutil.JSON(`{"data":{"total":1,"list":[{"ltWnAmt":7654321.5}]}}`))
	if _, ok := checkWinning(client, aggNow(t)); ok {
		t.Error("ok = true, want false for an unparseable amount")
	}
	if out := logs.String(); !strings.Contains(out, "ltWnAmt") || strings.Contains(out, "7654321") {
		t.Errorf("logs = %s, want the field name without its value", out)
	}
}

// A redirect target is logged without the parts that can identify the account or
// the session.
func TestLedgerRedirectLogHidesParameters(t *testing.T) {
	for _, suffix := range []string{"?userId=SECRET", ";jsessionid=SECRET", "#SECRET"} {
		logs := testutil.CaptureLogs(t)
		client, _ := checkClient(testutil.StubResponse{Status: 302, Header: http.Header{"Location": {"/errorPage" + suffix}}})
		if _, ok := checkWinning(client, aggNow(t)); ok {
			t.Error("ok = true, want false for a redirect")
		}
		if out := logs.String(); !strings.Contains(out, `"location":"/errorPage"`) || strings.Contains(out, "SECRET") {
			t.Errorf("logs = %s, want the redirect path only", out)
		}
	}
}
