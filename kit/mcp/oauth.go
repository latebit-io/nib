package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/internal/atomicfile"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/filelock"
	"github.com/latebit-io/nib/kit/internal/httporigin"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// ErrNoLoginNeeded is [Login]'s error when no sign-in was asked.
var ErrNoLoginNeeded = errors.New("the server did not ask for a sign-in")

// LoginRequiredError reports a server that needs a sign-in.
type LoginRequiredError struct{ Server string }

// Error implements error.
func (e *LoginRequiredError) Error() string {
	return fmt.Sprintf("MCP server %s needs you to sign in", e.Server)
}

// maxTokenFileBytes caps the token file.
const maxTokenFileBytes = 1 << 20

// TokenStore keeps sign-ins to HTTP servers, one per address.
type TokenStore struct {
	path string
	mu   sync.Mutex
}

// OpenTokenStore returns the store kept at path.
func OpenTokenStore(path string) *TokenStore { return &TokenStore{path: path} }

// DefaultTokenPath is the store's default path in nib's directory.
func DefaultTokenPath() (string, error) {
	path, err := userconfig.Path("mcp-auth.json")
	if err != nil {
		return "", fmt.Errorf("mcp: %w", err)
	}
	return path, nil
}

// grant is one sign-in.
type grant struct {
	ClientID     string           `json:"client_id"`
	ClientSecret string           `json:"client_secret,omitempty"`
	TokenURL     string           `json:"token_url"`
	AuthStyle    oauth2.AuthStyle `json:"auth_style,omitempty"`
	// Resource is the token's audience, sent again on refresh.
	Resource string        `json:"resource"`
	Token    *oauth2.Token `json:"token"`
}

type tokenFile struct {
	Servers map[string]grant `json:"servers"`
}

// read returns the file's content; missing means empty.
func (s *TokenStore) read() (tokenFile, error) {
	f := tokenFile{Servers: map[string]grant{}}
	if _, err := filecap.ReadJSON(s.path, maxTokenFileBytes, "MCP token store", &f); err != nil {
		return tokenFile{}, fmt.Errorf("mcp: %w", err)
	}
	if f.Servers == nil {
		f.Servers = map[string]grant{}
	}
	return f, nil
}

// load returns the sign-in for a server address, or nil.
func (s *TokenStore) load(endpoint string) (*grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return nil, err
	}
	g, ok := f.Servers[canonical(endpoint)]
	if !ok || g.Token == nil {
		return nil, nil
	}
	return &g, nil
}

// update changes one entry under a cross-process lock.
func (s *TokenStore) update(endpoint string, g *grant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := filelock.Lock(s.path + ".lock")
	if err != nil {
		return fmt.Errorf("mcp: lock token store: %w", err)
	}
	defer unlock()
	f, err := s.read()
	if err != nil {
		return err
	}
	if g == nil {
		delete(f.Servers, canonical(endpoint))
	} else {
		f.Servers[canonical(endpoint)] = *g
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("mcp: encode token store: %w", err)
	}
	return atomicfile.Write(s.path, data, 0o700, 0o600)
}

// canonical normalizes a server address into a store key.
func canonical(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		u.Host = u.Hostname()
	}
	u.Fragment, u.RawFragment = "", ""
	escaped := strings.TrimSuffix(u.EscapedPath(), "/")
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return endpoint
	}
	u.Path, u.RawPath = path, escaped
	return u.String()
}

// authHandler gives the SDK's transport one server's stored token.
type authHandler struct {
	server, endpoint string
	store            *TokenStore
	noTLS            error // why the endpoint may not carry a token

	mu     sync.Mutex
	loaded bool // the store was read
	source oauth2.TokenSource
}

// newAuthHandler returns server's handler; tokens need TLS or localhost.
func newAuthHandler(server Server, store *TokenStore) *authHandler {
	return &authHandler{server: server.Name, endpoint: server.URL, store: store, noTLS: requireTLS(server.URL)}
}

// TokenSource implements [sdkauth.OAuthHandler]. Nil means no token.
func (h *authHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	if h.noTLS != nil {
		return nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loaded {
		return h.source, nil
	}
	g, err := h.store.load(h.endpoint)
	if err != nil {
		return nil, err
	}
	h.loaded = true
	if g != nil {
		h.source = newGrantSource(h.server, h.endpoint, h.store, *g)
	}
	return h.source, nil
}

// Authorize implements [sdkauth.OAuthHandler]; the store is reread next time.
func (h *authHandler) Authorize(_ context.Context, _ *http.Request, resp *http.Response) error {
	h.mu.Lock()
	h.loaded, h.source = false, nil
	h.mu.Unlock()
	if err := resp.Body.Close(); err != nil {
		slog.Debug("mcp: close refused response", "err", err)
	}
	if h.noTLS != nil {
		return fmt.Errorf("mcp: %s asks for an OAuth sign-in, which needs https: %w", h.server, h.noTLS)
	}
	return &LoginRequiredError{Server: h.server}
}

// refreshTimeout bounds a token refresh, which gets no context.
const refreshTimeout = 30 * time.Second

// grantSource supplies a sign-in's token, refreshing and storing it.
type grantSource struct {
	server, endpoint string
	store            *TokenStore
	base             oauth2.TokenSource

	mu    sync.Mutex
	grant grant
	saved oauth2.Token // the token as last kept in the store
}

func newGrantSource(server, endpoint string, store *TokenStore, g grant) *grantSource {
	cfg := &oauth2.Config{ClientID: g.ClientID, ClientSecret: g.ClientSecret,
		Endpoint: oauth2.Endpoint{TokenURL: g.TokenURL, AuthStyle: g.AuthStyle}}
	// Redirects stay within the token endpoint's origin.
	client := httporigin.Client(g.TokenURL, nil)
	client.Timeout, client.Transport = refreshTimeout, resourceParam{resource: g.Resource}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, client)
	return &grantSource{server: server, endpoint: endpoint, store: store,
		base: cfg.TokenSource(ctx, g.Token), grant: g, saved: *g.Token}
}

// Token implements [oauth2.TokenSource]; the lock covers refresh and save.
func (s *grantSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.grant.Token.Valid() {
		if err := requireTLS(s.grant.TokenURL); err != nil {
			return nil, fmt.Errorf("mcp: refresh: %w", err)
		}
	}
	tok, err := s.base.Token()
	if err != nil {
		retrieve, ok := errors.AsType[*oauth2.RetrieveError](err)
		if s.grant.Token.RefreshToken == "" || (ok && retrieve.ErrorCode == "invalid_grant") {
			return nil, fmt.Errorf("%w: %w", &LoginRequiredError{Server: s.server}, err)
		}
		return nil, err
	}
	s.grant.Token = tok
	if !sameToken(tok, &s.saved) {
		if err := s.store.update(s.endpoint, &s.grant); err != nil {
			// A failed save is retried on the next call.
			slog.Warn("mcp: keep refreshed token", "server", s.server, "err", err)
		} else {
			s.saved = *tok
		}
	}
	return tok, nil
}

// sameToken reports whether two tokens hold the same credentials.
func sameToken(a, b *oauth2.Token) bool {
	return a.AccessToken == b.AccessToken && a.RefreshToken == b.RefreshToken && a.Expiry.Equal(b.Expiry)
}

// resourceParam adds the granted resource to a refresh request.
type resourceParam struct{ resource string }

// RoundTrip implements [http.RoundTripper].
func (t resourceParam) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.resource == "" || req.Body == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	if closeErr := req.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("mcp: refresh: %w", err)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, fmt.Errorf("mcp: refresh: %w", err)
	}
	form.Set("resource", t.resource)
	encoded := form.Encode()
	req = req.Clone(req.Context())
	req.Body, req.ContentLength = io.NopCloser(strings.NewReader(encoded)), int64(len(encoded))
	return http.DefaultTransport.RoundTrip(req)
}

// LoginOptions say how the person reaches the sign-in page.
type LoginOptions struct {
	// Open opens an address in the person's browser.
	Open func(url string) error
	// Notify tells the person what is happening.
	Notify func(msg string)
	// Timeout bounds the wait for the person.
	Timeout time.Duration
}

// Login runs a browser OAuth sign-in and keeps it.
func Login(ctx context.Context, server Server, store *TokenStore, opts LoginOptions) error {
	if server.URL == "" {
		return fmt.Errorf("mcp: %s is not an HTTP server", server.Name)
	}
	if err := requireTLS(server.URL); err != nil {
		return fmt.Errorf("mcp: an OAuth sign-in needs https: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("mcp: listen for the sign-in redirect: %w", err)
	}
	cb := newCallback(ln)
	defer cb.close()

	var resource atomic.Value // what the authorization request named, for refreshing
	var signedIn atomic.Bool
	config := &sdkauth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &sdkauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: brand.Name, RedirectURIs: []string{cb.redirect},
			GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
			TokenEndpointAuthMethod: "none",
		}},
		RedirectURL:         cb.redirect,
		Client:              signInClient(),
		RequestRefreshToken: true,
		AuthorizationCodeFetcher: func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
			if u, err := url.Parse(args.URL); err == nil {
				resource.Store(u.Query().Get("resource"))
			}
			return cb.wait(ctx, args.URL, opts)
		},
		NewTokenSource: func(_ context.Context, cfg *oauth2.Config, tok *oauth2.Token) (oauth2.TokenSource, error) {
			res, _ := resource.Load().(string) // always a string: only Store above sets it
			g := grant{
				ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
				TokenURL: cfg.Endpoint.TokenURL, AuthStyle: cfg.Endpoint.AuthStyle,
				Resource: res, Token: tok,
			}
			if err := store.update(server.URL, &g); err != nil {
				return nil, err
			}
			signedIn.Store(true)
			return newGrantSource(server.Name, server.URL, store, g), nil
		},
	}
	if server.ClientID != "" {
		config.PreregisteredClient = &oauthex.ClientCredentials{ClientID: server.ClientID}
	}
	handler, err := sdkauth.NewAuthorizationCodeHandler(config)
	if err != nil {
		return fmt.Errorf("mcp: sign-in: %w", err)
	}
	client, err := NewHTTPClient(server.URL, HTTPOptions{Headers: server.Headers, Auth: handler})
	if err != nil {
		return err
	}
	if err := client.Initialize(ctx); err != nil {
		return err
	}
	if err := client.Close(); err != nil {
		slog.Debug("mcp: close after sign-in", "err", err)
	}
	if !signedIn.Load() {
		return ErrNoLoginNeeded
	}
	return nil
}

// callback receives the authorization server's redirect on this machine.
type callback struct {
	redirect string
	server   *http.Server
	results  chan url.Values
}

func newCallback(ln net.Listener) *callback {
	cb := &callback{
		redirect: fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port),
		results:  make(chan url.Values, 1),
	}
	cb.server = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(cb.serve)}
	go func() {
		if err := cb.server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("mcp: sign-in redirect listener", "err", err)
		}
	}()
	return cb
}

// serve takes one redirect; its page echoes nothing.
func (cb *callback) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/callback" {
		http.NotFound(w, r)
		return
	}
	select {
	case cb.results <- r.URL.Query():
	default: // a redirect is already waiting to be read
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := io.WriteString(w, brand.Name+": you can close this tab and return to the terminal.\n"); err != nil {
		slog.Debug("mcp: sign-in page", "err", err)
	}
}

// wait announces the sign-in address and awaits the redirect.
func (cb *callback) wait(ctx context.Context, address string, opts LoginOptions) (*sdkauth.AuthorizationResult, error) {
	if err := requireTLS(address); err != nil {
		return nil, fmt.Errorf("mcp: refusing to open the sign-in page: %w", err)
	}
	notify := func(msg string) {
		if opts.Notify != nil {
			opts.Notify(msg)
		}
	}
	notify("Sign in at: " + address)
	if opts.Open != nil {
		if err := opts.Open(address); err != nil {
			notify("No browser opened (" + err.Error() + "); open the address by hand.")
		}
	}
	timeout := cmp.Or(opts.Timeout, 5*time.Minute)
	select {
	case q := <-cb.results:
		if q.Get("code") == "" {
			return nil, errors.New("mcp: the sign-in did not complete")
		}
		return &sdkauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
	case <-time.After(timeout):
		return nil, errors.New("mcp: gave up waiting for the sign-in")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (cb *callback) close() {
	if err := cb.server.Close(); err != nil {
		slog.Debug("mcp: close sign-in listener", "err", err)
	}
}

// requireTLS refuses an address neither https nor local.
func requireTLS(address string) error {
	u, err := httporigin.Page(address)
	if err != nil {
		return err
	}
	if u.Scheme == "http" && !httporigin.Loopback(u.Hostname()) {
		return fmt.Errorf("%s must be https unless it is on this machine", httporigin.Of(address)) // a redirect's query may carry a code
	}
	return nil
}
