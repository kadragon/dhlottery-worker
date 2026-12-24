package httpclient

import (
	"errors"
	"net/url"
	"testing"
)

func TestStripURL(t *testing.T) {
	cause := errors.New("timeout")
	got := StripURL(&url.Error{Op: "Post", URL: "https://example.com/secret", Err: cause})
	if got.Error() != "Post: timeout" || !errors.Is(got, cause) {
		t.Errorf("StripURL = %v, want the operation and cause only", got)
	}
	if got := StripURL(cause); got != cause {
		t.Errorf("StripURL = %v, want other errors unchanged", got)
	}
	if got := StripURL(nil); got != nil {
		t.Errorf("StripURL(nil) = %v", got)
	}
}
