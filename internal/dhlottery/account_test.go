package dhlottery

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

const roundJSON = `{"resultCode":null,"resultMessage":null,"data":{"result":{"ltEpsd":1206,"ltRflYmd":"20260110","ltRflHh":"20","ltRflMm":"00"},"gameMng":null}}`

func balanceFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "selectUserMndp-response.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func accountClient(handler func(int, testutil.RecordedRequest) (testutil.StubResponse, error)) *httpclient.Client {
	return httpclient.NewWithDoer(&testutil.StubDoer{Handler: handler})
}

func TestGetAccountInfoSuccess(t *testing.T) {
	client := accountClient(testutil.Sequence(testutil.JSON(roundJSON), testutil.JSON(balanceFixture(t))))
	info, err := getAccountInfo(client)
	if err != nil {
		t.Fatalf("getAccountInfo: %v", err)
	}
	if info.CurrentRound != 1206 {
		t.Errorf("CurrentRound = %d, want 1206", info.CurrentRound)
	}
	if info.Balance != 20000 {
		t.Errorf("Balance = %d, want 20000", info.Balance)
	}
}

func TestGetAccountInfoURLsAndMethod(t *testing.T) {
	stub := &testutil.StubDoer{Handler: testutil.Sequence(testutil.JSON(roundJSON), testutil.JSON(balanceFixture(t)))}
	client := httpclient.NewWithDoer(stub)
	if _, err := getAccountInfo(client); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stub.Requests[0].URL, "/lt645/selectThsLt645Info.do") {
		t.Errorf("req[0] = %s", stub.Requests[0].URL)
	}
	if !strings.Contains(stub.Requests[1].URL, "/mypage/selectUserMndp.do") {
		t.Errorf("req[1] = %s", stub.Requests[1].URL)
	}
	if stub.Requests[0].Method != http.MethodGet {
		t.Errorf("round API method = %s, want GET", stub.Requests[0].Method)
	}
	if got := stub.Requests[1]; got.Method != http.MethodGet || got.Header.Get("Referer") != "https://www.dhlottery.co.kr/mypage/home" {
		t.Errorf("balance API request = %s, Referer %q", got.Method, got.Header.Get("Referer"))
	}
}

func TestGetAccountInfoBalanceValues(t *testing.T) {
	cases := []struct {
		name string
		json string
		want int
	}{
		{"explicit", `{"data":{"userMndp":{"crntEntrsAmt":5000}}}`, 5000},
		{"zero", `{"data":{"userMndp":{"crntEntrsAmt":0}}}`, 0},
		{"large", `{"data":{"userMndp":{"crntEntrsAmt":1234567}}}`, 1234567},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			client := accountClient(testutil.Sequence(testutil.JSON(roundJSON), testutil.JSON(c.json)))
			info, err := getAccountInfo(client)
			if err != nil {
				t.Fatal(err)
			}
			if info.Balance != c.want {
				t.Errorf("Balance = %d, want %d", info.Balance, c.want)
			}
		})
	}
}

func TestGetAccountInfoDifferentRound(t *testing.T) {
	client := accountClient(testutil.Sequence(
		testutil.JSON(`{"data":{"result":{"ltEpsd":998}}}`),
		testutil.JSON(balanceFixture(t)),
	))
	info, err := getAccountInfo(client)
	if err != nil {
		t.Fatal(err)
	}
	if info.CurrentRound != 998 {
		t.Errorf("CurrentRound = %d, want 998", info.CurrentRound)
	}
}

// Every failure reaches the user through its message, so each one is pinned with
// its code.
func TestGetAccountInfoFailures(t *testing.T) {
	const (
		roundFailed   = "Account fetch failed at round API (url: https://www.dhlottery.co.kr/lt645/selectThsLt645Info.do): "
		balanceFailed = "Account fetch failed at balance API (url: https://www.dhlottery.co.kr/mypage/selectUserMndp.do): "
		badRound      = "Failed to parse lottery round from API: "
		badBalance    = "Failed to parse balance from API: "
		notJSON       = "invalid character '<' looking for beginning of value"
	)
	redirect := testutil.StubResponse{Status: 302, Header: http.Header{"Location": {"https://www.dhlottery.co.kr/login"}}}
	round := testutil.JSON(roundJSON)
	for name, tc := range map[string]struct {
		replies   []testutil.StubResponse
		msg, code string
	}{
		"round status":     {[]testutil.StubResponse{{Status: 500}}, roundFailed + "HTTP 500", "ACCOUNT_FETCH_FAILED"},
		"round redirect":   {[]testutil.StubResponse{redirect}, roundFailed + "HTTP 302 (Location: https://www.dhlottery.co.kr/login)", "ACCOUNT_FETCH_FAILED"},
		"round not JSON":   {[]testutil.StubResponse{testutil.JSON("<html>")}, badRound + notJSON, "ACCOUNT_PARSE_ROUND_FAILED"},
		"round missing":    {[]testutil.StubResponse{testutil.JSON("{}")}, badRound + "missing or invalid ltEpsd", "ACCOUNT_PARSE_ROUND_FAILED"},
		"round zero":       {[]testutil.StubResponse{testutil.JSON(`{"data":{"result":{"ltEpsd":0}}}`)}, badRound + "missing or invalid ltEpsd", "ACCOUNT_PARSE_ROUND_FAILED"},
		"balance status":   {[]testutil.StubResponse{round, {Status: 500}}, balanceFailed + "HTTP 500", "ACCOUNT_FETCH_FAILED"},
		"balance redirect": {[]testutil.StubResponse{round, redirect}, balanceFailed + "HTTP 302 (Location: https://www.dhlottery.co.kr/login)", "ACCOUNT_FETCH_FAILED"},
		"balance not JSON": {[]testutil.StubResponse{round, testutil.JSON("<html>")}, badBalance + notJSON, "ACCOUNT_PARSE_BALANCE_FAILED"},
		"balance missing":  {[]testutil.StubResponse{round, testutil.JSON(`{"data":{"userMndp":{}}}`)}, badBalance + "Missing crntEntrsAmt in API response", "ACCOUNT_PARSE_BALANCE_FAILED"},
		"balance negative": {[]testutil.StubResponse{round, testutil.JSON(balanceJSON(-1000))}, "Invalid balance: -1000 (must be >= 0)", "ACCOUNT_INVALID_DATA"},
	} {
		t.Run(name, func(t *testing.T) {
			info, err := getAccountInfo(accountClient(testutil.Sequence(tc.replies...)))
			if err == nil || err.Error() != tc.msg || dherr.Code(err) != tc.code || info != (AccountInfo{}) {
				t.Errorf("got (%+v, %v, code %q), want the error %q, code %q", info, err, dherr.Code(err), tc.msg, tc.code)
			}
		})
	}
}
