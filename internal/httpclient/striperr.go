package httpclient

import (
	"errors"
	"fmt"
	"net/url"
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
