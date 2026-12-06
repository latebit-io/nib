package mcp

import (
	"fmt"
	"net/http"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/latebit-io/nib/kit/internal/httporigin"
)

// HTTPOptions configure a Streamable HTTP server connection.
type HTTPOptions struct {
	// Headers are sent with every request.
	Headers map[string]string
	// Auth signs requests for a server requiring OAuth.
	Auth sdkauth.OAuthHandler
}

// NewHTTPClient prepares a Streamable HTTP connection to endpoint.
func NewHTTPClient(endpoint string, opts HTTPOptions) (*Client, error) {
	if _, err := httporigin.Page(endpoint); err != nil {
		return nil, fmt.Errorf("mcp: %w", err)
	}
	client := httporigin.Client(endpoint, opts.Headers)
	return &Client{transport: func() sdk.Transport {
		return &sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client, OAuthHandler: opts.Auth}
	}}, nil
}

// signInClient is the sign-in client: https or local only.
func signInClient() *http.Client {
	return &http.Client{Timeout: refreshTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= httporigin.MaxRedirects {
			return fmt.Errorf("stopped after %d redirects", httporigin.MaxRedirects)
		}
		if err := requireTLS(req.URL.String()); err != nil {
			return fmt.Errorf("refusing a redirect: %w", err)
		}
		if from := httporigin.Of(via[0].URL.String()); req.Method != http.MethodGet && httporigin.Of(req.URL.String()) != from {
			return fmt.Errorf("refusing to send a %s from %s on to another origin", req.Method, from)
		}
		return nil
	}}
}
