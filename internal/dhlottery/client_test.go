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
	if out := c.Buy(buyNow(t)); !out.Success {
		t.Errorf("Buy = %+v", out)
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
	s, next, ok := c.AggregateLedgerIncremental("20260401", parseTime(t, "2026-06-08T10:00:00+09:00"), nil)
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
	s, next, ok := c.AggregateLedgerIncremental("20260601", parseTime(t, "2026-06-08T10:00:00+09:00"), nil)
	if !ok || next != nil || s.CumulativePurchase != 14000 {
		t.Errorf("AggregateLedgerIncremental = %+v, next=%+v, ok=%v", s, next, ok)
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

	out := c.ReservePensionNextWeek()
	if out.Status != "success" || out.TargetRound != 304 {
		t.Errorf("ReservePensionNextWeek = %+v", out)
	}
}
