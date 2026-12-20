package animego

import (
	"net/http"
	"time"
)

func DefaultTransportForTest() *http.Transport {
	return defaultTransport()
}

func (c *Client) SetOwnedResponseHeaderTimeoutForTest(d time.Duration) {
	if c != nil && c.ownedTransport != nil {
		c.ownedTransport.ResponseHeaderTimeout = d
	}
}

func IsRetryableTransportErrorForTest(err error) bool {
	return isRetryableTransportError(err)
}
