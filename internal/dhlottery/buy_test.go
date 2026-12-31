package dhlottery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/notify"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

const roundJSON1203 = `{"data":{"result":{"ltEpsd":1203}}}`

var (
	readyOK        = testutil.JSON(`{"direct_yn":"N","ready_ip":"INTCOM2","ready_time":"0","ready_cnt":"0"}`)
	execBuySuccess = testutil.JSON(`{"loginYn":"Y","result":{"resultCode":"100","resultMsg":"Success"}}`)
)

// buyHandler routes the account, ready, and execBuy calls by URL.
func buyHandler(ready, exec testutil.StubResponse, readyErr, execErr error) func(int, testutil.RecordedRequest) (testutil.StubResponse, error) {
	return func(_ int, r testutil.RecordedRequest) (testutil.StubResponse, error) {
		switch {
		case strings.Contains(r.URL, "selectThsLt645Info"):
			return testutil.JSON(roundJSON1203), nil
		case strings.Contains(r.URL, "selectUserMndp"):
			return testutil.JSON(balanceJSON(50000)), nil
		case strings.HasPrefix(r.URL, winningLedgerURL):
			return testutil.JSON(`{"resultCode":null,"data":{"total":0,"list":[]}}`), nil
		case strings.Contains(r.URL, "egovUserReadySocket"):
			if readyErr != nil {
				return testutil.StubResponse{}, readyErr
			}
			return ready, nil
		case strings.Contains(r.URL, "execBuy"):
			if execErr != nil {
				return testutil.StubResponse{}, execErr
			}
			return exec, nil
		}
		return testutil.StubResponse{}, fmt.Errorf("unexpected url %s", r.URL)
	}
}

func buyClient(ready, exec testutil.StubResponse, readyErr, execErr error) (*httpclient.Client, *testutil.StubDoer) {
	stub := &testutil.StubDoer{Handler: buyHandler(ready, exec, readyErr, execErr)}
	return httpclient.NewWithDoer(stub), stub
}

// buyNow is a Monday run at the scheduled 10:00 KST.
func buyNow(t *testing.T) time.Time { return parseTime(t, "2026-05-11T10:00:00+09:00") }

func findRequest(stub *testutil.StubDoer, substr string) (testutil.RecordedRequest, bool) {
	for _, r := range stub.Requests {
		if strings.Contains(r.URL, substr) {
			return r, true
		}
	}
	return testutil.RecordedRequest{}, false
}

func execBuyForm(t *testing.T, stub *testutil.StubDoer) url.Values {
	t.Helper()
	req, ok := findRequest(stub, "execBuy")
	if !ok {
		t.Fatal("execBuy request not found")
	}
	v, err := url.ParseQuery(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// assertBuyFailed checks that nothing was spent and that the failure was
// notified once with exactly this message.
func assertBuyFailed(t *testing.T, spent int, col *notify.Collector, message string) {
	t.Helper()
	if spent != 0 {
		t.Errorf("spent = %d, want 0", spent)
	}
	payloads := col.Payloads()
	if len(payloads) != 1 {
		t.Fatalf("expected 1 payload, got %+v", payloads)
	}
	if p := payloads[0]; p.Type != notify.Error || p.Title != "로또 구매 실패" || p.Message != message {
		t.Errorf("payload = %+v, want message %q", p, message)
	}
}

func TestPurchaseReadyFailure(t *testing.T) {
	client, _ := buyClient(testutil.StubResponse{Status: 500}, execBuySuccess, nil, nil)
	col := &notify.Collector{}
	spent := purchaseLottery(client, buyNow(t), col)
	assertBuyFailed(t, spent, col, "구매 중 오류가 발생했습니다: Purchase ready failed: 500")
}

func TestPurchaseSuccess(t *testing.T) {
	client, stub := buyClient(readyOK, execBuySuccess, nil, nil)
	col := &notify.Collector{}
	if spent := purchaseLottery(client, buyNow(t), col); spent != 5000 {
		t.Fatalf("spent = %d, want 5000; payloads = %+v", spent, col.Payloads())
	}

	if _, ok := findRequest(stub, "egovUserReadySocket"); !ok {
		t.Error("ready endpoint should be called")
	}

	form := execBuyForm(t, stub)
	if form.Get("round") != "1203" {
		t.Errorf("round = %q", form.Get("round"))
	}
	if form.Get("direct") != "INTCOM2" {
		t.Errorf("direct = %q", form.Get("direct"))
	}
	if form.Get("gameCnt") != "5" {
		t.Errorf("gameCnt = %q", form.Get("gameCnt"))
	}
	if form.Get("nBuyAmount") != "5000" {
		t.Errorf("nBuyAmount = %q", form.Get("nBuyAmount"))
	}
	if form.Get("saleMdaDcd") != "10" {
		t.Errorf("saleMdaDcd = %q", form.Get("saleMdaDcd"))
	}
	var games []map[string]any
	if err := json.Unmarshal([]byte(form.Get("param")), &games); err != nil {
		t.Fatal(err)
	}
	if len(games) != 5 {
		t.Fatalf("submitted %d games, want 5", len(games))
	}
	for i, letter := range []string{"A", "B", "C", "D", "E"} {
		game := games[i]
		numbers, present := game["arrGameChoiceNum"]
		if game["alpabet"] != letter || game["genType"] != "0" || !present || numbers != nil {
			t.Errorf("expected auto-pick %s, got %v", letter, game)
		}
	}
	if form.Get("ROUND_DRAW_DATE") != "2026/05/16" { // the Saturday after buyNow
		t.Errorf("ROUND_DRAW_DATE = %q", form.Get("ROUND_DRAW_DATE"))
	}
	if form.Get("WAMT_PAY_TLMT_END_DT") != "2027/05/17" { // draw date + 1 year + 1 day
		t.Errorf("WAMT_PAY_TLMT_END_DT = %q", form.Get("WAMT_PAY_TLMT_END_DT"))
	}

	// Required AJAX headers on both ready and execBuy.
	for _, sub := range []string{"egovUserReadySocket", "execBuy"} {
		req, _ := findRequest(stub, sub)
		if req.Header.Get("Origin") != "https://ol.dhlottery.co.kr" ||
			req.Header.Get("Referer") != "https://ol.dhlottery.co.kr/olotto/game/game645.do" ||
			req.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			t.Errorf("%s missing AJAX headers: %v", sub, req.Header)
		}
	}

	want := []notify.Payload{{
		Type:    notify.Success,
		Title:   "로또 구매 완료",
		Message: "1203회 로또 구매를 완료했습니다.",
		Details: []notify.KV{
			{Key: "회차", Value: "1203회"},
			{Key: "결제금액", Value: "5,000원"},
			{Key: "잔액", Value: "45,000원"},
		},
	}}
	if got := col.Payloads(); !reflect.DeepEqual(got, want) {
		t.Errorf("payloads = %+v, want %+v", got, want)
	}
}

func TestPurchaseReadyIPUsed(t *testing.T) {
	client, stub := buyClient(testutil.JSON(`{"direct_yn":"N","ready_ip":"TESTSERVER","ready_time":"0","ready_cnt":"0"}`), execBuySuccess, nil, nil)
	purchaseLottery(client, buyNow(t), &notify.Collector{})
	if execBuyForm(t, stub).Get("direct") != "TESTSERVER" {
		t.Error("ready_ip should be used as direct param")
	}
}

func TestPurchaseLimitExceeded(t *testing.T) {
	exec := testutil.JSON(`{"loginYn":"Y","result":{"resultCode":"-7","resultMsg":"[온라인복권 주간 구매한도] 초과되었습니다."}}`)
	client, _ := buyClient(readyOK, exec, nil, nil)
	col := &notify.Collector{}
	spent := purchaseLottery(client, buyNow(t), col)
	assertBuyFailed(t, spent, col, "[온라인복권 주간 구매한도] 초과되었습니다.")
	if code := detailValue(col.Payloads()[0], "오류코드"); code != "-7" {
		t.Errorf("오류코드 = %q, want -7", code)
	}
}

func TestPurchaseNetworkErrorOnReady(t *testing.T) {
	client, _ := buyClient(readyOK, execBuySuccess, errors.New("Network error"), nil)
	col := &notify.Collector{}
	spent := purchaseLottery(client, buyNow(t), col)
	assertBuyFailed(t, spent, col, "구매 중 오류가 발생했습니다: Network error")
}

func TestPurchaseMissingReadyServer(t *testing.T) {
	for _, body := range []string{`{}`, `{"ready_ip":null}`, `{"ready_ip":" "}`} {
		t.Run(body, func(t *testing.T) {
			client, stub := buyClient(testutil.JSON(body), execBuySuccess, nil, nil)
			col := &notify.Collector{}
			spent := purchaseLottery(client, buyNow(t), col)
			if _, called := findRequest(stub, "execBuy"); called {
				t.Error("submitted without a ready server")
			}
			assertBuyFailed(t, spent, col, "구매 중 오류가 발생했습니다: Purchase ready failed: missing ready_ip")
		})
	}
}

func TestPurchaseUnconfirmedResult(t *testing.T) {
	for name, tc := range map[string]struct {
		response testutil.StubResponse
		err      error
		want     string
	}{
		"transport":   {err: errors.New("PRIVATE connection lost"), want: "통신 오류"},
		"server":      {response: testutil.StubResponse{Status: 502, Body: "PRIVATE"}, want: "HTTP 502"},
		"redirect":    {response: testutil.StubResponse{Status: 307}, want: "HTTP 307"},
		"read":        {response: testutil.StubResponse{Status: 200, ReadErr: errors.New("PRIVATE")}, want: "응답 읽기 실패"},
		"server read": {response: testutil.StubResponse{Status: 503, ReadErr: errors.New("PRIVATE")}, want: "HTTP 503"},
		"malformed":   {response: testutil.JSON("{PRIVATE"), want: "응답 읽기 실패"},
		"missing":     {response: testutil.JSON(`{}`), want: "응답 정보 누락"},
		"blank":       {response: testutil.JSON(`{"result":{"resultCode":" ","resultMsg":"PRIVATE"}}`), want: "응답 정보 누락"},
	} {
		t.Run(name, func(t *testing.T) {
			client, stub := buyClient(readyOK, tc.response, nil, tc.err)
			col := &notify.Collector{}
			spent := purchaseLottery(client, buyNow(t), col)
			got := col.Payloads()
			msg := notify.FormatCombined(got)
			if !strings.Contains(msg, tc.want) || !strings.Contains(msg, "재실행하지 말고") || strings.Contains(msg, "PRIVATE") {
				t.Errorf("Telegram = %q, want safe diagnostic %q and manual verification", msg, tc.want)
			}
			if spent != 0 || len(got) != 1 || got[0].Type != notify.Error ||
				got[0].Title != "로또 구매 결과 확인 필요" || !strings.Contains(got[0].Message, "구매 내역") || !strings.Contains(got[0].Message, "1203") {
				t.Errorf("spent = %d, payloads = %+v, want a request to verify the order", spent, got)
			}
			if len(stub.Requests) != 5 || !strings.Contains(stub.Requests[4].URL, "execBuy") {
				t.Errorf("want exactly one submission as the final request, got %d requests", len(stub.Requests))
			}
		})
	}
}

func TestPurchaseLedgerGuard(t *testing.T) {
	const prior = `{"ltGdsCd":"LO40","ltEpsd":1202}`
	const other = `{"ltGdsCd":"LP72","ltEpsd":1203}`
	const same = `{"ltGdsCd":"LO40","ltEpsd":1203,"ltWnAmt":null,"prchsQty":1}`
	page := func(total int, rows ...string) string {
		return fmt.Sprintf(`{"data":{"total":%d,"list":[%s]}}`, total, strings.Join(rows, ","))
	}
	for name, tc := range map[string]struct {
		pages []string
		want  notify.Type
	}{
		"existing order":        {[]string{page(1, same)}, notify.Warning},
		"later page":            {[]string{page(2, prior), page(2, same)}, notify.Warning},
		"unrelated orders":      {[]string{page(2, other), page(2, prior)}, notify.Success},
		"pension without round": {[]string{page(1, `{"ltGdsCd":"LP72"}`)}, notify.Success},
		"other product":         {[]string{page(1, `{"ltGdsCd":"SYNTHETIC","ltEpsd":1203}`)}, notify.Success},
		"blank product":         {[]string{page(1, `{"ltGdsCd":" ","ltEpsd":1203}`)}, notify.Error},
		"padded product":        {[]string{page(1, `{"ltGdsCd":" LO40 ","ltEpsd":1203}`)}, notify.Warning},
		"broken response":       {[]string{"{"}, notify.Error},
		"missing list":          {[]string{`{"data":{"total":0}}`}, notify.Error},
		"error with empty data": {[]string{`{"resultCode":"E001","data":{"total":0,"list":[]}}`}, notify.Error},
		"missing product":       {[]string{page(1, `{"ltEpsd":1203}`)}, notify.Error},
		"missing round":         {[]string{page(1, `{"ltGdsCd":"LO40"}`)}, notify.Error},
		"null row":              {[]string{page(1, "null")}, notify.Error},
		"incomplete":            {[]string{page(2, prior), page(2)}, notify.Error},
		"changing total":        {[]string{page(3, prior), page(2, other)}, notify.Error},
		"excess rows":           {[]string{page(1, prior, other)}, notify.Error},
	} {
		t.Run(name, func(t *testing.T) {
			client, stub := buyClient(readyOK, execBuySuccess, nil, nil)
			next := stub.Handler
			pages := 0
			stub.Handler = func(i int, req testutil.RecordedRequest) (testutil.StubResponse, error) {
				if !strings.HasPrefix(req.URL, winningLedgerURL) {
					return next(i, req)
				}
				u, err := url.Parse(req.URL)
				if err != nil {
					t.Fatal(err)
				}
				q := u.Query()
				if q.Get("srchStrDt") != "20260504" || q.Get("srchEndDt") != "20260511" || q.Get("pageNum") != fmt.Sprint(pages+1) || pages >= len(tc.pages) {
					t.Fatalf("unexpected ledger request %s", req.URL)
				}
				pages++
				return testutil.JSON(tc.pages[pages-1]), nil
			}
			col := &notify.Collector{}
			spent := purchaseLottery(client, buyNow(t), col)
			got := col.Payloads()
			if pages != len(tc.pages) || len(got) != 1 || got[0].Type != tc.want {
				t.Fatalf("pages = %d, payloads = %+v", pages, got)
			}
			_, ready := findRequest(stub, "egovUserReadySocket")
			_, sent := findRequest(stub, "execBuy")
			if tc.want == notify.Success {
				if !sent || spent != 5000 {
					t.Errorf("clear round blocked: spent=%d", spent)
				}
			} else if ready || sent || spent != 0 || !strings.Contains(got[0].Message, "1203") {
				t.Errorf("unsafe or unclear skip: spent=%d, requests=%d, payload=%+v", spent, len(stub.Requests), got)
			}
		})
	}
}
