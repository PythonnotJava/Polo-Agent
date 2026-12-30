// Package httpclient applies Polo's outbound HTTP policy.
package httpclient

import (
	"net/http"

	"polo-agent/internal/buildinfo"
)

// Do sets the app identity after provider headers have been applied.
func Do(client *http.Client, req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", buildinfo.ClientName)
	return client.Do(req)
}
