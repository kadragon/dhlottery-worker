package dhlottery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/notify"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

const pensionSession = "12345678901234567890123456789012.tail.of.session=="

// encResp builds an EL response whose q field is the real-encrypted canned JSON
// (the production code decrypts it with the matching session).
func encResp(t *testing.T, jsonStr string) testutil.StubResponse {
	t.Helper()
	q, err := EncryptElQ(jsonStr, pensionSession)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"q": q})
	return testutil.StubResponse{Status: 200, Body: string(body)}
}

// recordDecrypted decrypts an incoming EL request body and stores the parsed
// plaintext form so the test can assert on it.
func recordDecrypted(t *testing.T, r testutil.RecordedRequest, key string, into map[string]url.Values) {
	t.Helper()
	body, err := url.ParseQuery(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := DecryptElQ(body.Get("q"), pensionSession)
	if err != nil {
		t.Fatalf("decrypt request q: %v", err)
	}
	form, err := url.ParseQuery(plain)
	if err != nil {
		t.Fatal(err)
	}
	into[key] = form
}

type pensionScenario struct {
	round       string // roundRemainTime.do body; "" means the usual round 303
	deposit     string
	dup         string
	add         string
	firstErr    error
	addErr      error
	addResponse *testutil.StubResponse
}

func pensionClient(t *testing.T, s pensionScenario) (*httpclient.Client, map[string]url.Values, *testutil.StubDoer) {
	decrypted := map[string]url.Values{}
	stub := &testutil.StubDoer{Handler: func(_ int, r testutil.RecordedRequest) (testutil.StubResponse, error) {
		switch {
		case strings.Contains(r.URL, "TotalGame.jsp"):
			if s.firstErr != nil {
				return testutil.StubResponse{}, s.firstErr
			}
			return testutil.JSON("{}"), nil
		case strings.Contains(r.URL, "reserveGame.jsp"):
			return testutil.JSON("{}"), nil
		case strings.Contains(r.URL, "roundRemainTime.do"):
			if s.round != "" {
				return testutil.JSON(s.round), nil
			}
			return testutil.JSON(`{"resultCode":"100","resultMsg":"ok","ROUND":"303","DRAW_DATE":"2026-02-19"}`), nil
		case strings.Contains(r.URL, "checkDeposit.do"):
			recordDecrypted(t, r, "checkDeposit", decrypted)
			return encResp(t, s.deposit), nil
		case strings.Contains(r.URL, "checkMyReserve.do"):
			recordDecrypted(t, r, "checkMyReserve", decrypted)
			return encResp(t, s.dup), nil
		case strings.Contains(r.URL, "addMyReserve.do"):
			recordDecrypted(t, r, "addMyReserve", decrypted)
			if s.addErr != nil {
				return testutil.StubResponse{}, s.addErr
			}
			if s.addResponse != nil {
				return *s.addResponse, nil
			}
			return encResp(t, s.add), nil
		}
		return testutil.StubResponse{}, fmt.Errorf("unexpected %s", r.URL)
	}}
	client := httpclient.NewWithDoer(stub)
	client.SetCookie("JSESSIONID", pensionSession)
	return client, decrypted, stub
}

// assertNotReserved checks that nothing was spent and that the reason was
// notified once, exactly as want.
func assertNotReserved(t *testing.T, spent int, col *notify.Collector, want notify.Payload) {
	t.Helper()
	if spent != 0 {
		t.Errorf("spent = %d, want 0", spent)
	}
	if got := col.Payloads(); !reflect.DeepEqual(got, []notify.Payload{want}) {
		t.Errorf("payloads = %+v, want only %+v", got, want)
	}
}

func reserveFailure(message string, details ...notify.KV) notify.Payload {
	return notify.Payload{Type: notify.Error, Title: "연금복권 예약 실패", Message: message, Details: details}
}

func TestPensionReserveSuccess(t *testing.T) {
	client, decrypted, _ := pensionClient(t, pensionScenario{
		deposit: `{"resultCode":"100","resultMsg":"조회 성공","deposit":"10000"}`,
		dup:     `{"resultCode":"100","resultMsg":"예약 조회 성공","doubleRound":[]}`,
		add:     `{"resultCode":"100","resultMsg":"예약 성공","reserveOrderNo":"A-1","reserveOrderDate":"2026-02-18 17:00:00"}`,
	})
	col := &notify.Collector{}
	if spent := reservePensionNextWeek(client, col); spent != 5000 {
		t.Fatalf("spent = %d, want 5000; payloads = %+v", spent, col.Payloads())
	}

	// Real-crypto round trip: the server-side decrypt of our request must show
	// the correct next round and win date.
	if decrypted["checkMyReserve"].Get("nextRound") != "304" ||
		decrypted["checkMyReserve"].Get("repeatRoundCnt") != "1" ||
		decrypted["checkMyReserve"].Get("winDate") != "" {
		t.Errorf("checkMyReserve form = %v", decrypted["checkMyReserve"])
	}
	for _, call := range []string{"checkMyReserve", "addMyReserve"} {
		form := decrypted[call]
		if form.Get("totalBuyCnt") != "5" || form.Get("totalBuyAmt") != "5000" {
			t.Errorf("%s: expected five tickets for 5000 KRW, got %v", call, form)
		}
	}
	if decrypted["addMyReserve"].Get("winDate") != "2026.02.26" {
		t.Errorf("addMyReserve winDate = %q, want 2026.02.26", decrypted["addMyReserve"].Get("winDate"))
	}

	want := []notify.Payload{{
		Type:    notify.Success,
		Title:   "연금복권 예약 완료",
		Message: "304회 연금복권 예약을 완료했습니다.",
		Details: []notify.KV{
			{Key: "대상회차", Value: "304회"},
			{Key: "예약금액", Value: "5,000원"},
			{Key: "예약번호", Value: "A-1"},
		},
	}}
	if got := col.Payloads(); !reflect.DeepEqual(got, want) {
		t.Errorf("payloads = %+v, want %+v", got, want)
	}
}

func TestPensionReserveDuplicate(t *testing.T) {
	client, _, stub := pensionClient(t, pensionScenario{
		deposit: `{"resultCode":"100","deposit":"10000"}`,
		dup:     `{"resultCode":"100","doubleRound":[{"doubleRound":"304","doubleCnt":"5"}]}`,
	})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, notify.Payload{
		Type:    notify.Warning,
		Title:   "연금복권 예약 건너뜀",
		Message: "대상 회차(304회)가 이미 예약되어 예약을 건너뜁니다.",
		Details: []notify.KV{{Key: "중복회차", Value: "304회 5매"}},
	})
	if _, called := findRequest(stub, "addMyReserve"); called {
		t.Error("addMyReserve should not be called when duplicate exists")
	}
}

func TestPensionReserveInsufficientDeposit(t *testing.T) {
	client, _, stub := pensionClient(t, pensionScenario{
		deposit: `{"resultCode":"100","deposit":"3000"}`,
	})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, notify.Payload{
		Type:    notify.Warning,
		Title:   "연금복권 예약 건너뜀",
		Message: "연금복권 예약에 필요한 예치금이 부족하여 예약을 건너뜁니다.",
		Details: []notify.KV{
			{Key: "대상회차", Value: "304회"},
			{Key: "필요금액", Value: "5,000원"},
			{Key: "보유예치금", Value: "3,000원"},
		},
	})
	if _, called := findRequest(stub, "checkMyReserve"); called {
		t.Error("the reserve flow should stop at the deposit check")
	}
}

func TestPensionReserveDepositRefused(t *testing.T) {
	client, _, stub := pensionClient(t, pensionScenario{deposit: `{"resultCode":"E003","resultMsg":"조회 불가"}`})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 예치금 조회에 실패했습니다: 조회 불가",
		notify.KV{Key: "오류코드", Value: "E003"}, notify.KV{Key: "대상회차", Value: "304회"}))
	if _, called := findRequest(stub, "checkMyReserve"); called {
		t.Error("the reserve flow should stop at the deposit check")
	}
}

func TestPensionReserveUnreadableDeposit(t *testing.T) {
	client, _, _ := pensionClient(t, pensionScenario{deposit: `{"resultCode":"100","deposit":""}`})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 예치금 값을 파싱하지 못했습니다."))
}

func TestPensionReserveDuplicateAuthError(t *testing.T) {
	client, _, stub := pensionClient(t, pensionScenario{
		deposit: `{"resultCode":"100","deposit":"10000"}`,
		dup:     `{"resultCode":"E001","resultMsg":"로그인후 이용하시기 바랍니다.","doubleRound":[]}`,
	})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 중복 예약 확인에 실패했습니다: 로그인후 이용하시기 바랍니다.", notify.KV{Key: "오류코드", Value: "E001"}, notify.KV{Key: "대상회차", Value: "304회"}))
	if _, called := findRequest(stub, "addMyReserve"); called {
		t.Error("addMyReserve should not be called when the duplicate check fails")
	}
}

func TestPensionReserveRefused(t *testing.T) {
	client, _, _ := pensionClient(t, pensionScenario{
		deposit: `{"resultCode":"100","deposit":"10000"}`,
		dup:     `{"resultCode":"100","doubleRound":[]}`,
		add:     `{"resultCode":"E002","resultMsg":"예약 불가"}`,
	})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 예약 요청에 실패했습니다: 예약 불가", notify.KV{Key: "오류코드", Value: "E002"}, notify.KV{Key: "대상회차", Value: "304회"}))
}

// The draw date comes from the site, so an answer without a usable one stops the
// reserve with a notification and never reaches the reserve requests.
func TestPensionReserveUnusableDrawDate(t *testing.T) {
	for name, tc := range map[string]struct{ field, shown string }{
		"missing":        {``, `""`},
		"null":           {`,"DRAW_DATE":null`, `""`},
		"empty":          {`,"DRAW_DATE":""`, `""`},
		"not a date":     {`,"DRAW_DATE":"미정"`, `"미정"`},
		"no such day":    {`,"DRAW_DATE":"2026-02-30"`, `"2026-02-30"`},
		"dashes only":    {`,"DRAW_DATE":"--"`, `"--"`},
		"misplaced dash": {`,"DRAW_DATE":"2026-0-219"`, `"2026-0-219"`},
		"slash":          {`,"DRAW_DATE":"2026/02/19"`, `"2026/02/19"`},
		"year and month": {`,"DRAW_DATE":"2026-02"`, `"2026-02"`},
	} {
		t.Run(name, func(t *testing.T) {
			client, _, stub := pensionClient(t, pensionScenario{round: `{"resultCode":"100","ROUND":"303"` + tc.field + `}`})
			col := &notify.Collector{}
			spent := reservePensionNextWeek(client, col)
			assertNotReserved(t, spent, col, reserveFailure("연금복권 예약 중 오류가 발생했습니다: Invalid draw date: "+tc.shown,
				notify.KV{Key: "오류코드", Value: "PENSION_INVALID_DRAW_DATE"}))
			if _, called := findRequest(stub, "checkDeposit"); called {
				t.Error("the reserve flow should stop at the round lookup")
			}
		})
	}
}

// Both date formats give the same win date.
func TestPensionReserveUndashedDrawDate(t *testing.T) {
	client, decrypted, _ := pensionClient(t, pensionScenario{
		round:   `{"resultCode":"100","ROUND":"303","DRAW_DATE":"20260219"}`,
		deposit: `{"resultCode":"100","deposit":"5000"}`,
		dup:     `{"resultCode":"100","doubleRound":[]}`,
		add:     `{"resultCode":"100","reserveOrderNo":"A-1"}`,
	})
	if spent := reservePensionNextWeek(client, &notify.Collector{}); spent != 5000 {
		t.Fatalf("spent = %d, want 5000", spent)
	}
	if got := decrypted["addMyReserve"].Get("winDate"); got != "2026.02.26" {
		t.Errorf("winDate = %q, want 2026.02.26", got)
	}
}

func TestPensionReserveBootstrapError(t *testing.T) {
	client, _, _ := pensionClient(t, pensionScenario{
		firstErr: dherr.New("EL session failed", "PENSION_BOOTSTRAP_FAILED"),
	})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 예약 중 오류가 발생했습니다: EL session failed", notify.KV{Key: "오류코드", Value: "PENSION_BOOTSTRAP_FAILED"}))
}

func TestPensionReserveGenericError(t *testing.T) {
	client, _, _ := pensionClient(t, pensionScenario{
		firstErr: errors.New("fetch failed"),
	})
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 예약 중 오류가 발생했습니다: fetch failed", notify.KV{Key: "오류코드", Value: "PENSION_UNEXPECTED_ERROR"}))
}

func TestPensionReserveMissingSession(t *testing.T) {
	// No JSESSIONID/DHJSESSIONID cookie -> postEncrypted fails at getSessionID.
	stub := &testutil.StubDoer{Handler: func(_ int, r testutil.RecordedRequest) (testutil.StubResponse, error) {
		switch {
		case strings.Contains(r.URL, "TotalGame.jsp"), strings.Contains(r.URL, "reserveGame.jsp"):
			return testutil.JSON("{}"), nil
		case strings.Contains(r.URL, "roundRemainTime.do"):
			return testutil.JSON(`{"resultCode":"100","ROUND":"303","DRAW_DATE":"2026-02-19"}`), nil
		}
		return testutil.StubResponse{}, fmt.Errorf("unexpected %s", r.URL)
	}}
	client := httpclient.NewWithDoer(stub)
	col := &notify.Collector{}
	spent := reservePensionNextWeek(client, col)
	assertNotReserved(t, spent, col, reserveFailure("연금복권 예약 중 오류가 발생했습니다: Missing session cookie for pension reserve", notify.KV{Key: "오류코드", Value: "PENSION_AUTH_MISSING"}, notify.KV{Key: "대상회차", Value: "304회"}))
}

func TestPensionReserveIncompleteDuplicateCheck(t *testing.T) {
	for _, dup := range []string{
		`{"resultCode":"100"}`,
		`{"resultCode":"100","doubleRound":null}`,
		`{"resultCode":"100","doubleRound":[{"doubleRound":"303"},{"doubleCnt":"5"}]}`,
		`{"resultCode":"100","doubleRound":[{"doubleRound":"unknown"}]}`,
	} {
		t.Run(dup, func(t *testing.T) {
			client, _, stub := pensionClient(t, pensionScenario{
				deposit: `{"resultCode":"100","deposit":"10000"}`,
				dup:     dup,
				add:     `{"resultCode":"100","reserveOrderNo":"A-1"}`,
			})
			col := &notify.Collector{}
			spent := reservePensionNextWeek(client, col)
			if _, called := findRequest(stub, "addMyReserve"); called {
				t.Error("submitted without a conclusive duplicate check")
			}
			assertNotReserved(t, spent, col, reserveFailure("연금복권 중복 예약 확인에 실패했습니다. 예약 내역을 확인해주세요.",
				notify.KV{Key: "대상회차", Value: "304회"}))
		})
	}
}

func TestPensionUnconfirmedSubmission(t *testing.T) {
	for name, tc := range map[string]struct {
		body     string
		response *testutil.StubResponse
		err      error
		want     string
	}{
		"transport":        {err: errors.New("PRIVATE connection lost"), want: "통신 오류"},
		"server":           {response: &testutil.StubResponse{Status: 502, Body: "PRIVATE"}, want: "HTTP 502"},
		"redirect":         {response: &testutil.StubResponse{Status: 307}, want: "HTTP 307"},
		"read":             {response: &testutil.StubResponse{Status: 200, ReadErr: errors.New("PRIVATE")}, want: "응답 읽기 실패"},
		"server read":      {response: &testutil.StubResponse{Status: 503, ReadErr: errors.New("PRIVATE")}, want: "HTTP 503"},
		"malformed":        {body: "{PRIVATE", want: "응답 읽기 실패"},
		"missing envelope": {response: &testutil.StubResponse{Status: 200, Body: "{}"}, want: "응답 정보 누락"},
		"missing code":     {body: "{}", want: "응답 정보 누락"},
		"blank code":       {body: `{"resultCode":" ","resultMsg":"PRIVATE","reserveOrderNo":"PRIVATE"}`, want: "응답 정보 누락"},
		"missing order":    {body: `{"resultCode":"100","reserveOrderNo":" "}`, want: "응답 정보 누락"},
	} {
		t.Run(name, func(t *testing.T) {
			client, _, stub := pensionClient(t, pensionScenario{
				deposit: `{"resultCode":"100","deposit":"10000"}`,
				dup:     `{"resultCode":"100","doubleRound":[]}`,
				add:     tc.body, addErr: tc.err, addResponse: tc.response,
			})
			col := &notify.Collector{}
			spent := reservePensionNextWeek(client, col)
			got := col.Payloads()
			msg := notify.FormatCombined(got)
			if !strings.Contains(msg, tc.want) || !strings.Contains(msg, "재실행하지 말고") || strings.Contains(msg, "PRIVATE") {
				t.Errorf("Telegram = %q, want safe diagnostic %q and manual verification", msg, tc.want)
			}
			if spent != 0 || len(got) != 1 || got[0].Type != notify.Error || !strings.Contains(got[0].Message, "예약 내역") || !strings.Contains(got[0].Message, "304") {
				t.Errorf("spent = %d, payloads = %+v", spent, got)
			}
			if len(stub.Requests) != 6 || !strings.Contains(stub.Requests[5].URL, "addMyReserve") {
				t.Errorf("want one final submission, got %d requests", len(stub.Requests))
			}
		})
	}
}
