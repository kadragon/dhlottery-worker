package notify

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

func installDoer(t *testing.T, handler func(int, testutil.RecordedRequest) (testutil.StubResponse, error)) *testutil.StubDoer {
	t.Helper()
	t.Setenv("TELEGRAM_BOT_TOKEN", "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11")
	t.Setenv("TELEGRAM_CHAT_ID", "987654321")

	stub := &testutil.StubDoer{Handler: handler}
	origDoer, origSleep := doer, sleepFn
	doer = stub
	sleepFn = func(time.Duration) {}
	t.Cleanup(func() { doer, sleepFn = origDoer, origSleep })
	return stub
}

func okResp() testutil.StubResponse { return testutil.StubResponse{Status: 200, Body: `{"ok":true}`} }
func statusResp(s int) testutil.StubResponse {
	return testutil.StubResponse{Status: s, Body: `{"ok":false}`}
}

func TestSendURLAndBody(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(okResp()))

	ok := SendCombinedNotification([]Payload{Payload{Type: Success, Title: "Test Title", Message: "Test Message"}})
	if !ok {
		t.Fatal("expected success")
	}
	if len(stub.Requests) != 1 {
		t.Fatalf("expected 1 request, got %d", len(stub.Requests))
	}
	req := stub.Requests[0]
	if !strings.Contains(req.URL, "https://api.telegram.org/bot") ||
		!strings.Contains(req.URL, "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11") ||
		!strings.Contains(req.URL, "/sendMessage") {
		t.Errorf("unexpected URL: %s", req.URL)
	}
	if req.Method != http.MethodPost {
		t.Errorf("method = %s", req.Method)
	}

	var body telegramMessage
	if err := json.Unmarshal([]byte(req.Body), &body); err != nil {
		t.Fatal(err)
	}
	if body.ChatID != "987654321" {
		t.Errorf("chat_id = %q", body.ChatID)
	}
	if body.ParseMode != "Markdown" {
		t.Errorf("parse_mode = %q", body.ParseMode)
	}
	if !strings.Contains(body.Text, "Test Title") {
		t.Errorf("text missing title: %q", body.Text)
	}
}

func TestFormatMessageDetailsAndEmoji(t *testing.T) {
	cases := []struct {
		typ   Type
		emoji string
	}{
		{Success, "✅"},
		{Warning, "⚠️"},
		{Error, "❌"},
	}
	for _, c := range cases {
		stub := installDoer(t, testutil.Sequence(okResp()))
		SendCombinedNotification([]Payload{{
			Type:    c.typ,
			Title:   "T",
			Message: "M",
			Details: []KV{{Key: "회차", Value: "1145회"}, {Key: "Game_Count", Value: "5"}},
		}})
		var body telegramMessage
		json.Unmarshal([]byte(stub.Requests[0].Body), &body)
		if want := c.emoji + " *T*\n\nM\n\n- 회차: 1145회\n- Game\\_Count: 5"; body.Text != want {
			t.Errorf("type %s: text = %q, want %q", c.typ, body.Text, want)
		}
	}
}

func TestPermanent4xxNoRetry(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(statusResp(400)))
	if SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected false on 400")
	}
	if len(stub.Requests) != 1 {
		t.Errorf("expected 1 attempt, got %d", len(stub.Requests))
	}
}

func TestPermanent401NoRetry(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(statusResp(401)))
	if SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected false on 401")
	}
	if len(stub.Requests) != 1 {
		t.Errorf("expected 1 attempt, got %d", len(stub.Requests))
	}
}

// retryLog is the log entry of a failed attempt that is tried again.
func retryLog(attempt float64, message, reasonField string, reason any) map[string]any {
	return map[string]any{
		"level": "warn", "message": message, logger.FieldEvent: "telegram_retry_attempt", "attempt": attempt, reasonField: reason,
	}
}

func TestNetworkErrorRetriesThenFails(t *testing.T) {
	logs := testutil.CaptureLogs(t)

	stub := installDoer(t, func(int, testutil.RecordedRequest) (testutil.StubResponse, error) {
		return testutil.StubResponse{}, errors.New("Network error")
	})
	if SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected false after network failures")
	}
	if len(stub.Requests) != 3 {
		t.Errorf("expected 3 attempts (1+2 retries), got %d", len(stub.Requests))
	}
	want := []map[string]any{
		retryLog(1, "Telegram send failed, retrying", logger.FieldError, "Network error"),
		retryLog(2, "Telegram send failed, retrying", logger.FieldError, "Network error"),
		{"level": "error", "message": "Failed to send Telegram notification", logger.FieldEvent: "telegram_combined_send_failed", logger.FieldError: "Network error"},
	}
	if got := logs.Entries(t); !reflect.DeepEqual(got, want) {
		t.Errorf("logs = %v\nwant   %v", got, want)
	}
}

// Send errors reach the log, so they must not carry the request URL. The cause
// must survive.
func TestSendErrorOmitsRequestURL(t *testing.T) {
	const token = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	for name, tc := range map[string]struct{ token, cause string }{
		"transport error":     {token, "dial tcp: timeout"},
		"request build error": {token + "\x7f", "invalid control character"},
	} {
		t.Run(name, func(t *testing.T) {
			logged := testutil.CaptureLogs(t)
			installDoer(t, func(_ int, req testutil.RecordedRequest) (testutil.StubResponse, error) {
				// A real *http.Client wraps transport failures this way.
				return testutil.StubResponse{}, &url.Error{Op: "Post", URL: req.URL, Err: errors.New("dial tcp: timeout")}
			})
			t.Setenv("TELEGRAM_BOT_TOKEN", tc.token)

			if SendCombinedNotification([]Payload{{Type: Success, Title: "T", Message: "M"}}) {
				t.Error("expected false when the send fails")
			}
			if got := logged.String(); strings.Contains(got, token) || strings.Contains(got, "api.telegram.org") {
				t.Error("log carries the request URL")
			}
			if !strings.Contains(logged.String(), tc.cause) {
				t.Errorf("log lost the cause %q", tc.cause)
			}
		})
	}
}

func TestRetryLogsOneBasedAttempt(t *testing.T) {
	logs := testutil.CaptureLogs(t)

	installDoer(t, testutil.Sequence(statusResp(500)))
	SendCombinedNotification([]Payload{Payload{Type: Error, Title: "T", Message: "M"}})
	want := []map[string]any{
		retryLog(1, "Telegram API error, retrying", logger.FieldStatus, 500.0),
		retryLog(2, "Telegram API error, retrying", logger.FieldStatus, 500.0),
		{"level": "error", "message": "Telegram notification failed after retries", logger.FieldEvent: "telegram_final_failure",
			"failureEvent": "telegram_combined_send_failed", "attempts": 3.0, logger.FieldStatus: 500.0},
	}
	if got := logs.Entries(t); !reflect.DeepEqual(got, want) {
		t.Errorf("logs = %v\nwant   %v", got, want)
	}
}

func TestRetryOn5xxThenFails(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(statusResp(500)))
	if SendCombinedNotification([]Payload{Payload{Type: Error, Title: "T", Message: "M"}}) {
		t.Error("expected false after 5xx")
	}
	if len(stub.Requests) != 3 {
		t.Errorf("expected 3 attempts, got %d", len(stub.Requests))
	}
}

func TestRetryRecoversOn503ThenSuccess(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(statusResp(503), okResp()))
	if !SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected success after recovery")
	}
	if len(stub.Requests) != 2 {
		t.Errorf("expected 2 attempts, got %d", len(stub.Requests))
	}
}

func TestRetryOn429(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(statusResp(429), okResp()))
	if !SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected success after 429 retry")
	}
	if len(stub.Requests) != 2 {
		t.Errorf("expected 2 attempts, got %d", len(stub.Requests))
	}
}

func TestSuccessImmediate(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(okResp()))
	if !SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected immediate success")
	}
	if len(stub.Requests) != 1 {
		t.Errorf("expected 1 attempt, got %d", len(stub.Requests))
	}
}

func TestSendCombined(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(okResp()))
	ok := SendCombinedNotification([]Payload{
		{Type: Success, Title: "First", Message: "First message"},
		{Type: Warning, Title: "Second", Message: "m"},
	})
	if !ok {
		t.Error("expected success")
	}
	if len(stub.Requests) != 1 {
		t.Fatalf("expected exactly 1 request, got %d", len(stub.Requests))
	}
	var body telegramMessage
	if err := json.Unmarshal([]byte(stub.Requests[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	const want = "✅ *First*\n\nFirst message\n\n---\n\n⚠️ *Second*\n\nm"
	if body.Text != want {
		t.Errorf("combined text = %q, want %q", body.Text, want)
	}
}

func TestSendCombinedEmpty(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(okResp()))
	if !SendCombinedNotification(nil) {
		t.Error("empty payloads should return true")
	}
	if len(stub.Requests) != 0 {
		t.Errorf("empty payloads should not call API, got %d requests", len(stub.Requests))
	}
}

func TestSendCombinedFailsAfterRetries(t *testing.T) {
	installDoer(t, func(int, testutil.RecordedRequest) (testutil.StubResponse, error) {
		return testutil.StubResponse{}, errors.New("Network error")
	})
	if SendCombinedNotification([]Payload{{Type: Success, Title: "T", Message: "m"}}) {
		t.Error("expected false after all retries fail")
	}
}

func TestMissingEnvDoesNotCallAPI(t *testing.T) {
	stub := installDoer(t, func(int, testutil.RecordedRequest) (testutil.StubResponse, error) {
		t.Error("API must not be called when credentials are missing")
		return testutil.StubResponse{}, nil
	})
	t.Setenv("TELEGRAM_BOT_TOKEN", "") // empty -> env.Get errors

	if SendCombinedNotification([]Payload{Payload{Type: Success, Title: "T", Message: "M"}}) {
		t.Error("expected false when token missing")
	}
	if len(stub.Requests) != 0 {
		t.Errorf("no outbound request expected, got %d", len(stub.Requests))
	}
}

func TestEscapeMarkdown(t *testing.T) {
	if got := escapeMarkdown(`a_b*c` + "`d`" + `[e`); !strings.Contains(got, `\_`) || !strings.Contains(got, `\*`) {
		t.Errorf("escapeMarkdown = %q", got)
	}
	if got := escapeMarkdown(`a\b`); !strings.Contains(got, `\\`) {
		t.Errorf("backslash not escaped: %q", got)
	}
}

func TestUnconfirmedDelivery(t *testing.T) {
	for _, body := range []string{"", `{"ok":false}`, `{}`, `<html>maintenance</html>`, `{"ok":true`} {
		t.Run(body, func(t *testing.T) {
			stub := installDoer(t, testutil.Sequence(testutil.JSON(body)))
			if SendCombinedNotification([]Payload{{Type: Success, Title: "T"}}) {
				t.Error("unconfirmed delivery would skip the undelivered copy")
			}
			if len(stub.Requests) != 1 {
				t.Error("an ambiguous response must not cause a duplicate send")
			}
		})
	}
}

func TestTelegramRateLimitWait(t *testing.T) {
	for name, tc := range map[string]struct {
		limited testutil.StubResponse
		wait    time.Duration
	}{
		"body":       {testutil.StubResponse{Status: 429, Body: `{"ok":false,"parameters":{"retry_after":5}}`}, 5 * time.Second},
		"header":     {testutil.StubResponse{Status: 429, Header: http.Header{"Retry-After": {"5"}}}, 5 * time.Second},
		"one second": {testutil.StubResponse{Status: 429, Header: http.Header{"Retry-After": {"1"}}}, time.Second},
		"maximum":    {testutil.StubResponse{Status: 429, Body: `{"ok":false,"parameters":{"retry_after":10}}`}, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			var elapsed time.Duration
			stub := installDoer(t, func(_ int, _ testutil.RecordedRequest) (testutil.StubResponse, error) {
				if elapsed < tc.wait {
					return tc.limited, nil
				}
				return okResp(), nil
			})
			sleepFn = func(d time.Duration) { elapsed += d }
			if !SendCombinedNotification([]Payload{{Title: "T"}}) || elapsed != tc.wait || len(stub.Requests) != 2 {
				t.Errorf("waited %v over %d calls, want one retry after %v", elapsed, len(stub.Requests), tc.wait)
			}
		})
	}
}

func TestTelegramLongRateLimit(t *testing.T) {
	stub := installDoer(t, testutil.Sequence(testutil.StubResponse{Status: 429, Body: `{"ok":false,"parameters":{"retry_after":3600}}`}))
	sleepFn = func(time.Duration) { t.Error("unexpected wait") }
	if SendCombinedNotification([]Payload{{Title: "T"}}) || len(stub.Requests) != 1 {
		t.Error("long rate limit should go directly to the undelivered fallback")
	}
}
