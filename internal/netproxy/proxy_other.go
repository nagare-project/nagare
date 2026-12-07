//go:build !windows

package netproxy

import (
	"net/http"
	"net/url"
)

func platformProxyForRequest(*http.Request) (*url.URL, error) {
	return nil, nil
}
