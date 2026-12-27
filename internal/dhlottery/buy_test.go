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

func TestPurchaseExecutionFailure(t *testing.T) {
	client, _ := buyClient(readyOK, testutil.StubResponse{Status: 502}, nil, nil)
	col := &notify.Collector{}
	spent := purchaseLottery(client, buyNow(t), col)
	assertBuyFailed(t, spent, col, "구매 중 오류가 발생했습니다: Purchase execution failed: 502")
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
	var games []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(form.Get("param")), &games); err != nil {
		t.Fatal(err)
	}
	if len(games) != 5 {
		t.Fatalf("submitted %d games, want 5", len(games))
	}
	for i, letter := range []string{"A", "B", "C", "D", "E"} {
		game := games[i]
		if string(game["alpabet"]) != fmt.Sprintf("%q", letter) ||
			string(game["genType"]) != `"0"` || string(game["arrGameChoiceNum"]) != "null" {
			t.Errorf("expected auto-pick %s, got %s", letter, game)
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

func TestPurchaseNetworkErrorOnExecution(t *testing.T) {
	client, stub := buyClient(readyOK, execBuySuccess, nil, errors.New("Network error"))
	col := &notify.Collector{}
	spent := purchaseLottery(client, buyNow(t), col)
	assertBuyFailed(t, spent, col, "구매 중 오류가 발생했습니다: Network error")
	attempts := 0
	for _, req := range stub.Requests {
		if strings.Contains(req.URL, "execBuy") {
			attempts++
		}
	}
	if attempts != 1 {
		t.Errorf("submitted %d orders after an ambiguous failure, want 1", attempts)
	}
}

func TestPurchaseCollectorSuccess(t *testing.T) {
	client, _ := buyClient(readyOK, execBuySuccess, nil, nil)
	col := &notify.Collector{}
	purchaseLottery(client, buyNow(t), col)
	if len(col.Payloads()) != 1 || col.Payloads()[0].Type != notify.Success {
		t.Errorf("expected 1 success payload, got %+v", col.Payloads())
	}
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
	for _, body := range []string{`{}`, `{"result":{"resultCode":" ","resultMsg":"Success"}}`} {
		t.Run(body, func(t *testing.T) {
			client, _ := buyClient(readyOK, testutil.JSON(body), nil, nil)
			col := &notify.Collector{}
			spent := purchaseLottery(client, buyNow(t), col)
			got := col.Payloads()
			if spent != 0 || len(got) != 1 || got[0].Type != notify.Error ||
				got[0].Title != "로또 구매 결과 확인 필요" || !strings.Contains(got[0].Message, "구매 내역") {
				t.Errorf("spent = %d, payloads = %+v, want a request to verify the order", spent, got)
			}
		})
	}
}
