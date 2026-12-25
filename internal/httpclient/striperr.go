package httpclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// StripURL drops the request URL from an error of net/http or net/url, keeping
// the operation and the cause. Use it before logging an error of a request
// whose URL embeds a credential or a secret ID.
func StripURL(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s: %w", uerr.Op, uerr.Err)
	}
	return err
}

// StripJSONValue drops the number that json quotes in a type mismatch ("number
// 1500.5" becomes "number"): it can be an account amount, and run logs are
// public. The field name and the types stay.
func StripJSONValue(err error) error {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		typeErr.Value, _, _ = strings.Cut(typeErr.Value, " ")
	}
	return err
}
