package httpclient

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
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

func TestStripJSONValue(t *testing.T) {
	var v struct {
		Amount int `json:"amount"`
	}
	got := StripJSONValue(json.Unmarshal([]byte(`{"amount":7654321.5}`), &v))
	if got == nil || strings.Contains(got.Error(), "7654321") || !strings.Contains(got.Error(), "amount") {
		t.Errorf("StripJSONValue = %v, want the field without its value", got)
	}
	cause := errors.New("other")
	if got := StripJSONValue(cause); got != cause {
		t.Errorf("StripJSONValue = %v, want other errors unchanged", got)
	}
	if got := StripJSONValue(nil); got != nil {
		t.Errorf("StripJSONValue(nil) = %v", got)
	}
}
