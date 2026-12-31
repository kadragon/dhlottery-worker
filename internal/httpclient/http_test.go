package httpclient_test

import (
	"net/http"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

func setCookieResp(values ...string) testutil.StubResponse {
	return testutil.StubResponse{Status: 200, Header: http.Header{"Set-Cookie": values}, Body: "<html></html>"}
}

func newClient(handler func(int, testutil.RecordedRequest) (testutil.StubResponse, error)) (*httpclient.Client, *testutil.StubDoer) {
	doer := &testutil.StubDoer{Handler: handler}
	return httpclient.NewWithDoer(doer), doer
}

func TestCaptureSingleCookie(t *testing.T) {
	client, _ := newClient(testutil.Sequence(setCookieResp("JSESSIONID=abc123; Path=/; HttpOnly")))
	if _, err := client.Fetch("https://example.com", httpclient.RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := client.Cookie("JSESSIONID"); got != "abc123" {
		t.Errorf("JSESSIONID = %q, want abc123", got)
	}
}

func TestPreserveEqualsInCookieValue(t *testing.T) {
	client, _ := newClient(testutil.Sequence(setCookieResp("DHJSESSIONID=abc.def==; Path=/; HttpOnly")))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	if got := client.Cookie("DHJSESSIONID"); got != "abc.def==" {
		t.Errorf("DHJSESSIONID = %q, want abc.def==", got)
	}
}

func TestCaptureMultipleCookies(t *testing.T) {
	client, _ := newClient(testutil.Sequence(setCookieResp("session=xyz789; Path=/", "lang=ko; Path=/")))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	if client.Cookie("session") != "xyz789" || client.Cookie("lang") != "ko" {
		t.Errorf("cookies = %q,%q", client.Cookie("session"), client.Cookie("lang"))
	}
}

func TestNoSetCookie(t *testing.T) {
	client, _ := newClient(testutil.Sequence(testutil.StubResponse{Status: 200, Body: "ok"}))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	if client.CookieHeader() != "" {
		t.Errorf("expected no cookies, got %q", client.CookieHeader())
	}
}

func TestIncludeCookiesInSubsequentRequest(t *testing.T) {
	client, doer := newClient(testutil.Sequence(
		setCookieResp("JSESSIONID=abc123; Path=/"),
		testutil.StubResponse{Status: 200, Body: "ok"},
	))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	client.Fetch("https://example.com/page", httpclient.RequestOptions{})

	if got := doer.Requests[1].Header.Get("Cookie"); got != "JSESSIONID=abc123" {
		t.Errorf("Cookie header = %q, want JSESSIONID=abc123", got)
	}
}

func TestCookieHeaderOrder(t *testing.T) {
	client, doer := newClient(testutil.Sequence(
		setCookieResp("session=xyz; Path=/", "lang=ko; Path=/"),
		testutil.StubResponse{Status: 200, Body: "ok"},
	))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	client.Fetch("https://example.com/page", httpclient.RequestOptions{})

	if got := doer.Requests[1].Header.Get("Cookie"); got != "session=xyz; lang=ko" {
		t.Errorf("Cookie header = %q, want insertion order session=xyz; lang=ko", got)
	}
}

func TestNoCookieHeaderWhenEmpty(t *testing.T) {
	client, doer := newClient(testutil.Sequence(testutil.StubResponse{Status: 200, Body: "ok"}))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	if _, ok := doer.Requests[0].Header["Cookie"]; ok {
		t.Error("Cookie header should be absent when no cookies stored")
	}
}

func TestUpdateExistingCookie(t *testing.T) {
	client, _ := newClient(testutil.Sequence(
		setCookieResp("session=initial; Path=/"),
		setCookieResp("session=updated; Path=/"),
	))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	client.Fetch("https://example.com/update", httpclient.RequestOptions{})
	if client.Cookie("session") != "updated" {
		t.Errorf("session = %q, want updated", client.Cookie("session"))
	}
}

func TestMixedUpdateAndAdd(t *testing.T) {
	client, _ := newClient(testutil.Sequence(
		setCookieResp("session=v1; Path=/"),
		setCookieResp("session=v2; Path=/", "user=john; Path=/"),
	))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	client.Fetch("https://example.com/auth", httpclient.RequestOptions{})
	if client.Cookie("session") != "v2" || client.Cookie("user") != "john" {
		t.Errorf("session=%q user=%q", client.Cookie("session"), client.Cookie("user"))
	}
}

func TestCookieOverwriteWarningHidesValue(t *testing.T) {
	logs := testutil.CaptureLogs(t)

	client, _ := newClient(testutil.Sequence(
		setCookieResp("session=abc; Path=/"),
		setCookieResp("session=xyz; Path=/"),
	))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	client.Fetch("https://example.com/page", httpclient.RequestOptions{})

	// The whole entry is compared, so it cannot carry either cookie value.
	want := []map[string]any{{
		"level": "warn", "message": "Cookie overwritten with different value", "event": "cookie_overwritten", "name": "session",
	}}
	if got := logs.Entries(t); !reflect.DeepEqual(got, want) {
		t.Errorf("logs = %v, want %v", got, want)
	}
}

func TestNoWarnSameValue(t *testing.T) {
	logs := testutil.CaptureLogs(t)

	client, _ := newClient(testutil.Sequence(
		setCookieResp("session=abc; Path=/"),
		setCookieResp("session=abc; Path=/"),
	))
	client.Fetch("https://example.com", httpclient.RequestOptions{})
	client.Fetch("https://example.com/page", httpclient.RequestOptions{})

	if got := logs.Entries(t); got != nil {
		t.Errorf("should not log when value unchanged: %v", got)
	}
}

func TestTransientStatus(t *testing.T) {
	for _, code := range []int{408, 425, 429, 500, 502, 503, 504} {
		if !httpclient.TransientStatus(code) {
			t.Errorf("TransientStatus(%d) = false, want true", code)
		}
	}
	for _, code := range []int{200, 204, 302, 400, 401, 403, 404, 501} {
		if httpclient.TransientStatus(code) {
			t.Errorf("TransientStatus(%d) = true, want false", code)
		}
	}
}
func TestCookieDeletion(t *testing.T) {
	for _, attr := range []string{"Max-Age=0", "Expires=Thu, 01 Jan 1970 00:00:00 GMT"} {
		t.Run(attr, func(t *testing.T) {
			client, stub := newClient(testutil.Sequence(
				setCookieResp("userId=old", "lang=ko"),
				setCookieResp("userId=deleted; Path=/; "+attr),
				setCookieResp("userId=new"),
			))
			for i := range 3 {
				if _, err := client.Fetch("https://example.com", httpclient.RequestOptions{}); err != nil {
					t.Fatal(err)
				}
				if i == 1 && client.Cookie("userId") != "" {
					t.Error("deleted cookie still present")
				}
			}
			if got := stub.Requests[2].Header.Get("Cookie"); got != "lang=ko" {
				t.Errorf("after deletion, Cookie = %q", got)
			}
			if got := client.CookieHeader(); got != "lang=ko; userId=new" {
				t.Errorf("after reissue, Cookie = %q", got)
			}
		})
	}
}

func TestCookieValues(t *testing.T) {
	client, _ := newClient(testutil.Sequence(setCookieResp(
		`userId=""`, `lang="ko kr"`,
		"session=active; Max-Age=60; Expires=Thu, 01 Jan 1970 00:00:00 GMT",
	)))
	if _, err := client.Fetch("https://example.com", httpclient.RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := client.Cookie("userId"); got != "" {
		t.Errorf("empty cookie = %q", got)
	}
	if got := client.CookieHeader(); got != `userId=""; lang="ko kr"; session=active` {
		t.Errorf("Cookie = %q", got)
	}
}

func TestLongCookieLifetime(t *testing.T) {
	client, _ := newClient(testutil.Sequence(setCookieResp("session=active; Max-Age=9999999999")))
	if _, err := client.Fetch("https://example.com", httpclient.RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := client.Cookie("session"); got != "active" {
		t.Errorf("cookie with a long positive lifetime = %q, want active", got)
	}
}

func TestCookieExpiresBetweenRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, _ := newClient(testutil.Sequence(setCookieResp("session=short; Max-Age=1", "lang=ko")))
		if _, err := client.Fetch("https://example.com", httpclient.RequestOptions{}); err != nil {
			t.Fatal(err)
		}
		if client.Cookie("session") != "short" {
			t.Fatal("cookie missing before expiry")
		}
		time.Sleep(time.Second)
		if client.Cookie("session") != "" || client.CookieHeader() != "lang=ko" {
			t.Error("expired cookie still present")
		}
	})
}

func TestFetchOmitsExpiredCookie(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, doer := newClient(testutil.Sequence(
			setCookieResp("session=short; Max-Age=1", "lang=ko"),
			testutil.StubResponse{Status: 200},
		))
		if _, err := client.Fetch("https://example.com", httpclient.RequestOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		// Fetch must handle expiry even when no Cookie lookup has cleaned the jar.
		if _, err := client.Fetch("https://example.com/page", httpclient.RequestOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := doer.Requests[1].Header.Get("Cookie"); got != "lang=ko" {
			t.Errorf("Cookie header = %q, want lang=ko", got)
		}
	})
}
