package dhlottery

import (
	"strings"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/notify"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

func facadeClient(handler func(int, testutil.RecordedRequest) (testutil.StubResponse, error)) *Client {
	return &Client{
		http:      httpclient.NewWithDoer(&testutil.StubDoer{Handler: handler}),
		collector: &notify.Collector{},
	}
}

func TestNewClient(t *testing.T) {
	c := NewClient()
	if c.Collector() == nil {
		t.Error("NewClient should provide a collector")
	}
}

func TestClientLogin(t *testing.T) {
	t.Setenv("USER_ID", "u")
	t.Setenv("PASSWORD", "p")
	c := facadeClient(testutil.Sequence(sessionResp(), rsaResp(), loginSuccessResp()))
	if err := c.Login(); err != nil {
		t.Errorf("Login: %v", err)
	}
}

func TestClientGetAccountInfo(t *testing.T) {
	c := facadeClient(testutil.Sequence(testutil.JSON(roundJSON), testutil.JSON(balanceJSON(20000))))
	info, err := c.GetAccountInfo()
	if err != nil || info.Balance != 20000 || info.CurrentRound != 1206 {
		t.Errorf("GetAccountInfo = %+v, %v", info, err)
	}
}

func TestClientCheckDeposit(t *testing.T) {
	c := facadeClient(testutil.Sequence(testutil.JSON(roundJSON), testutil.JSON(balanceJSON(50000))))
	ok, err := c.CheckDeposit(constants.WeeklyCombinedRequiredBalance)
	if err != nil || !ok {
		t.Errorf("CheckDeposit = %v, %v", ok, err)
	}
}

func TestClientBuy(t *testing.T) {
	c := facadeClient(buyHandler(readyOK, execBuySuccess, nil, nil))
	if spent := c.Buy(buyNow(t)); spent != 5000 {
		t.Errorf("Buy = %d, want 5000", spent)
	}
}

func TestClientCheckWinning(t *testing.T) {
	c := facadeClient(testutil.Sequence(testutil.StubResponse{
		Status: 200,
		Body:   ledgerFixture(t),
	}))
	monday := parseTime(t, "2026-05-11T10:00:00+09:00")
	for week, round := range []int{1223, 1224, 316} {
		results, ok := c.CheckWinning(monday.AddDate(0, 0, 7*week))
		if !ok || len(results) != 1 || results[0].RoundNumber != round {
			t.Errorf("week %d: want only round %d, got %+v", week, round, results)
		}
	}
}

func TestClientAggregateLedgerFullScan(t *testing.T) {
	c := facadeClient(testutil.Sequence(
		testutil.StubResponse{Status: 200, Body: ledgerFixture(t)},
		testutil.StubResponse{Status: 200, Body: `{"data":{"total":0,"list":[]}}`},
	))
	t.Setenv("LEDGER_START_DATE", "20260401")
	s, next, ok := c.AggregateLedgerIncremental(parseTime(t, "2026-06-08T10:00:00+09:00"), nil)
	if !ok || s.CumulativePurchase != 14000 || s.CumulativeWinning != 2001005000 {
		t.Errorf("full scan = %+v, ok=%v", s, ok)
	}
	if next == nil || next.Through != "2026-05-04" || next.Purchase != 14000 || next.Winning != 2001005000 {
		t.Errorf("settled checkpoint = %+v", next)
	}
}

func TestClientAggregateLedgerIncremental(t *testing.T) {
	c := facadeClient(testutil.Sequence(testutil.StubResponse{
		Status: 200,
		Body:   ledgerFixture(t),
	}))
	t.Setenv("LEDGER_START_DATE", "20260601")
	s, next, ok := c.AggregateLedgerIncremental(parseTime(t, "2026-06-08T10:00:00+09:00"), nil)
	if !ok || next != nil || s.CumulativePurchase != 14000 {
		t.Errorf("AggregateLedgerIncremental = %+v, next=%+v, ok=%v", s, next, ok)
	}
}

// The ledger is read from LEDGER_START_DATE, or from the default without it. A
// malformed value fails the scan before any request.
func TestClientAggregateLedgerStartDate(t *testing.T) {
	now := parseTime(t, "2026-06-08T10:00:00+09:00")
	for name, tc := range map[string]struct {
		env    string
		oldest string // srchStrDt of the last, oldest window; "" when the scan fails
	}{
		"set":       {"2026-03-03", "20260303"},
		"default":   {"", "20200101"},
		"malformed": {"foo", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LEDGER_START_DATE", tc.env)
			stub := &testutil.StubDoer{Handler: testutil.Sequence(testutil.JSON(`{"data":{"total":0,"list":[]}}`))}
			c := &Client{http: httpclient.NewWithDoer(stub), collector: &notify.Collector{}}

			_, _, ok := c.AggregateLedgerIncremental(now, nil)

			if ok != (tc.oldest != "") {
				t.Fatalf("ok = %v, want %v", ok, !ok)
			}
			oldest := ""
			for _, w := range windowsOf(t, stub) {
				if oldest == "" || w[0] < oldest {
					oldest = w[0]
				}
			}
			if oldest != tc.oldest {
				t.Errorf("oldest window start = %q, want %q", oldest, tc.oldest)
			}
		})
	}
}

func TestClientReservePension(t *testing.T) {
	stub := &testutil.StubDoer{Handler: func(_ int, r testutil.RecordedRequest) (testutil.StubResponse, error) {
		switch {
		case strings.Contains(r.URL, "TotalGame.jsp"), strings.Contains(r.URL, "reserveGame.jsp"):
			return testutil.JSON("{}"), nil
		case strings.Contains(r.URL, "roundRemainTime.do"):
			return testutil.JSON(`{"resultCode":"100","ROUND":"303","DRAW_DATE":"2026-02-19"}`), nil
		case strings.Contains(r.URL, "checkDeposit.do"):
			return encResp(t, `{"resultCode":"100","deposit":"10000"}`), nil
		case strings.Contains(r.URL, "checkMyReserve.do"):
			return encResp(t, `{"resultCode":"100","doubleRound":[]}`), nil
		case strings.Contains(r.URL, "addMyReserve.do"):
			return encResp(t, `{"resultCode":"100","resultMsg":"예약 성공","reserveOrderNo":"A-1"}`), nil
		}
		return testutil.StubResponse{}, nil
	}}
	c := &Client{http: httpclient.NewWithDoer(stub), collector: &notify.Collector{}}
	c.http.SetCookie("JSESSIONID", pensionSession)

	if spent := c.ReservePensionNextWeek(); spent != 5000 {
		t.Errorf("ReservePensionNextWeek = %d, want 5000", spent)
	}
}

// Every request of every flow carries the browser User-Agent.
func TestEveryRequestCarriesUserAgent(t *testing.T) {
	t.Setenv("USER_ID", "u")
	t.Setenv("PASSWORD", "p")
	now := parseTime(t, "2026-06-08T10:00:00+09:00")
	pension, _, pensionStub := pensionClient(t, pensionScenario{
		deposit: `{"resultCode":"100","deposit":"10000"}`,
		dup:     `{"resultCode":"100","doubleRound":[]}`,
		add:     `{"resultCode":"100","reserveOrderNo":"A-1"}`,
	})
	flows := map[string]struct {
		stub  *testutil.StubDoer
		run   func(c *Client)
		calls int
	}{
		"login with password expiry": {&testutil.StubDoer{Handler: testutil.Sequence(
			sessionResp(), rsaResp(), pswdExpiryRedirectResp(), testutil.StubResponse{Status: 200},
			testutil.JSON(`{"data":{"resultCnt":1}}`), testutil.StubResponse{Status: 200},
		)}, func(c *Client) { _ = c.Login() }, 6},
		"charge": {&testutil.StubDoer{Handler: testutil.Sequence(
			testutil.JSON(roundJSON), testutil.JSON(balanceJSON(0)), testutil.StubResponse{Status: 200},
		)}, func(c *Client) { _, _ = c.CheckDeposit(constants.WeeklyCombinedRequiredBalance) }, 3},
		"buy": {&testutil.StubDoer{Handler: buyHandler(readyOK, execBuySuccess, nil, nil)},
			func(c *Client) { c.Buy(now) }, 4},
		"pension": {pensionStub, func(c *Client) { c.http = pension; c.ReservePensionNextWeek() }, 6},
		"ledger": {&testutil.StubDoer{Handler: testutil.Sequence(testutil.JSON(`{"data":{"total":0,"list":[]}}`))},
			func(c *Client) { c.CheckWinning(now) }, 1},
	}
	for name, f := range flows {
		t.Run(name, func(t *testing.T) {
			f.run(&Client{http: httpclient.NewWithDoer(f.stub), collector: &notify.Collector{}})
			if len(f.stub.Requests) != f.calls {
				t.Errorf("requests = %d, want %d", len(f.stub.Requests), f.calls)
			}
			for _, req := range f.stub.Requests {
				if got := req.Header.Values("User-Agent"); len(got) != 1 || got[0] != constants.UserAgent {
					t.Errorf("%s: User-Agent = %q", req.URL, got)
				}
			}
		})
	}
}
