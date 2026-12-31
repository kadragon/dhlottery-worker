// Package httpclient is the HTTP client for the DHLottery sites: a browser
// User-Agent on every request, automatic, ordered cookie management, and manual
// redirect handling (3xx responses are returned as-is so callers can inspect
// Location and preserve cookies across hops).
package httpclient

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/logger"
)

// Doer performs an HTTP request. *http.Client satisfies it; tests inject fakes.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// RequestOptions configures a single request. Headers need no User-Agent.
type RequestOptions struct {
	Method  string
	Headers map[string]string
	Body    string
}

// TransientStatus reports whether an HTTP status is a transient failure worth
// retrying (timeout, too early, rate limit, server/gateway error). Any other
// non-2xx status is treated as permanent by the retrying callers.
func TransientStatus(code int) bool {
	switch code {
	case 408, 425, 429, 500, 502, 503, 504:
		return true
	}
	return false
}

// Response is a buffered HTTP response with decoding helpers.
type Response struct {
	Status int
	Header http.Header
	body   []byte
}

// Text returns the UTF-8 body.
func (r *Response) Text() string {
	return string(r.body)
}

// JSON unmarshals the UTF-8 body into v. Its error holds no value of the body.
func (r *Response) JSON(v any) error {
	return StripJSONValue(json.Unmarshal(r.body, v))
}

type storedCookie struct {
	value, pair string
	expires     time.Time
}

// Client manages cookies across requests.
type Client struct {
	doer    Doer
	order   []string
	cookies map[string]storedCookie
}

// New returns a Client backed by a real http.Client that does not follow
// redirects (so 3xx responses are returned to the caller).
func New() *Client {
	return NewWithDoer(&http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	})
}

// NewWithDoer returns a Client backed by the given Doer. Intended for tests.
func NewWithDoer(d Doer) *Client {
	return &Client{doer: d, cookies: map[string]storedCookie{}}
}

// Cookie returns the stored value for name, or "".
func (c *Client) Cookie(name string) string {
	c.dropExpired()
	return c.cookies[name].value
}

func (c *Client) dropExpired() {
	now := time.Now()
	c.order = slices.DeleteFunc(c.order, func(name string) bool {
		expires := c.cookies[name].expires
		if expires.IsZero() || expires.After(now) {
			return false
		}
		delete(c.cookies, name)
		return true
	})
}

// SetCookie sets a cookie value directly (used to seed sessions in tests).
func (c *Client) SetCookie(name, value string) {
	c.store(name, storedCookie{value: value, pair: name + "=" + value})
}

// CookieHeader returns the serialized Cookie header in insertion order.
func (c *Client) CookieHeader() string {
	c.dropExpired()
	parts := make([]string, 0, len(c.order))
	for _, name := range c.order {
		parts = append(parts, c.cookies[name].pair)
	}
	return strings.Join(parts, "; ")
}

func (c *Client) store(name string, cookie storedCookie) {
	if _, exists := c.cookies[name]; !exists {
		c.order = append(c.order, name)
	}
	c.cookies[name] = cookie
}

func (c *Client) capture(cookie *http.Cookie) {
	name := cookie.Name
	if existing, ok := c.cookies[name]; ok && existing.value != cookie.Value {
		logger.Warn("Cookie overwritten with different value", logger.Fields{
			"event": "cookie_overwritten",
			"name":  name,
		})
	}
	// Max-Age takes precedence over Expires. net/http maps Max-Age=0 to -1.
	expires := cookie.Expires
	if cookie.MaxAge != 0 {
		// Cap seconds before converting to nanoseconds to avoid wrapping into the past.
		seconds := min(int64(cookie.MaxAge), math.MaxInt64/int64(time.Second))
		expires = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	// Preserve quoting on the wire while exposing the decoded value to callers.
	req := http.Request{Header: make(http.Header)}
	req.AddCookie(cookie)
	c.store(name, storedCookie{value: cookie.Value, pair: req.Header.Get("Cookie"), expires: expires})
	c.dropExpired()
}

// Fetch performs a request, adding the User-Agent and stored cookies and
// capturing Set-Cookie. If reading the body fails, only Status is returned
// alongside the error.
func (c *Client) Fetch(rawURL string, opts RequestOptions) (*Response, error) {
	method := opts.Method
	if method == "" {
		method = http.MethodGet
	}

	var body io.Reader
	if opts.Body != "" {
		body = strings.NewReader(opts.Body)
	}

	req, err := http.NewRequestWithContext(context.Background(), method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", constants.UserAgent)
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}
	if cookieHeader := c.CookieHeader(); cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}

	resp, err := c.doer.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	for _, cookie := range resp.Cookies() {
		c.capture(cookie)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return &Response{Status: resp.StatusCode}, err
	}

	return &Response{
		Status: resp.StatusCode,
		Header: resp.Header,
		body:   raw,
	}, nil
}
