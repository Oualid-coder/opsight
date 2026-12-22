// Package readonly provides the HTTP transport used to talk to the observed
// system. It lets GET requests through and refuses everything else, so no
// code path of the server can change the state of what it observes.
package readonly

import (
	"fmt"
	"io"
	"net/http"
)

// Transport wraps a RoundTripper and rejects any method other than GET.
type Transport struct {
	Base http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return nil, fmt.Errorf("readonly: %s %s refused, only GET is allowed", req.Method, req.URL.Path)
	}
	return t.Base.RoundTrip(req)
}

// ReadAll reads at most limit bytes from r and fails if there is more.
func ReadAll(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

// ErrTooLarge reports a response body over the caller's limit.
var ErrTooLarge = fmt.Errorf("readonly: response body over the size limit")
