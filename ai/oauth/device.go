package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// oauthClient is the shared HTTP client for OAuth requests.
var oauthClient = &http.Client{Timeout: 30 * time.Second}

// tokenEndpointError is a non-200 response from an OAuth token endpoint.
type tokenEndpointError struct {
	label  string
	status int
	code   string // OAuth error code; empty for an unparsed body
	detail string // error description, falling back to code
}

// Error implements [error].
func (e *tokenEndpointError) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("%s: HTTP %d", e.label, e.status)
	}
	return fmt.Sprintf("%s: HTTP %d: %s", e.label, e.status, e.detail)
}

// grantRejected reports a refused grant: invalid_grant or a 401.
func (e *tokenEndpointError) grantRejected() bool {
	return e.code == "invalid_grant" || e.status == http.StatusUnauthorized
}

// deviceFlowConfig holds the endpoint configuration for a device code flow.
type deviceFlowConfig struct {
	// ClientID is the OAuth client identifier.
	ClientID string
	// DeviceCodeURL is the endpoint to request a device code.
	DeviceCodeURL string
	// TokenURL is the endpoint to exchange codes for tokens.
	TokenURL string
	// Scopes are the OAuth scopes to request.
	Scopes []string
	// GrantType is the grant type for the token request.
	GrantType string
}

// deviceCodeResponse is the RFC 8628 device code JSON response.
type deviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// tokenResponse is the JSON response from a token exchange.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	IDToken      string `json:"id_token"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

// requestDeviceCode starts an RFC 8628 device code flow.
func requestDeviceCode(ctx context.Context, cfg deviceFlowConfig) (*DeviceCode, *deviceCodeResponse, error) {
	data := url.Values{
		"client_id": {cfg.ClientID},
	}
	if len(cfg.Scopes) > 0 {
		data.Set("scope", strings.Join(cfg.Scopes, " "))
	}

	req, err := http.NewRequestWithContext(ctx, "POST", cfg.DeviceCodeURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, nil, fmt.Errorf("create device code request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := oauthClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("device code request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // close error dropped

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return nil, nil, fmt.Errorf("read device code response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("device code request: HTTP %d", resp.StatusCode)
	}

	var dcr deviceCodeResponse
	if err := json.Unmarshal(body, &dcr); err != nil {
		return nil, nil, fmt.Errorf("decode device code response: %w", err)
	}

	interval := dcr.Interval
	if interval < 5 {
		interval = 5
	}

	dc := &DeviceCode{
		DeviceCode:      dcr.DeviceCode,
		UserCode:        dcr.UserCode,
		VerificationURI: dcr.VerificationURI,
		Interval:        interval,
		ExpiresIn:       dcr.ExpiresIn,
	}
	return dc, &dcr, nil
}

// pollResult classifies a single token poll response.
type pollResult int

const (
	pollSuccess pollResult = iota
	pollPending
	pollSlowDown
)

// pollOnce makes a single token request and classifies the response.
func pollOnce(ctx context.Context, cfg deviceFlowConfig, dc *DeviceCode) (*tokenResponse, pollResult, error) {
	data := url.Values{
		"client_id":   {cfg.ClientID},
		"device_code": {dc.DeviceCode},
		"grant_type":  {cfg.GrantType},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", cfg.TokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, 0, fmt.Errorf("create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := oauthClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("token request: %w", err)
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8192))
	_ = resp.Body.Close() // close error dropped
	if readErr != nil {
		return nil, 0, fmt.Errorf("read token response: %w", readErr)
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, 0, fmt.Errorf("decode token response: %w", err)
	}

	switch tr.Error {
	case "":
		return &tr, pollSuccess, nil
	case "authorization_pending":
		return nil, pollPending, nil
	case "slow_down":
		return nil, pollSlowDown, nil
	case "expired_token":
		return nil, 0, fmt.Errorf("device code expired")
	case "access_denied":
		return nil, 0, fmt.Errorf("access denied by user")
	default:
		desc := tr.ErrorDesc
		if desc == "" {
			desc = tr.Error
		}
		return nil, 0, fmt.Errorf("token error: %s", desc)
	}
}

// pollDeviceToken polls until authorization, cancellation or the code's expiry.
func pollDeviceToken(ctx context.Context, cfg deviceFlowConfig, dc *DeviceCode) (*tokenResponse, error) {
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	interval := time.Duration(dc.Interval) * time.Second
	// One timer is reused across iterations.
	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("device code expired")
		}

		tr, result, err := pollOnce(ctx, cfg, dc)
		if err != nil {
			return nil, err
		}
		switch result {
		case pollSuccess:
			return tr, nil
		case pollSlowDown:
			interval += 5 * time.Second
		case pollPending:
			// continue polling
		}
		// interval may have grown on a slow_down response.
		timer.Reset(interval)
	}
}

// refreshAccessToken exchanges a refresh token for a new access token.
func refreshAccessToken(ctx context.Context, tokenURL, clientID, refreshToken string) (*tokenResponse, error) {
	return postTokenForm(ctx, tokenURL, "refresh", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
	})
}

// postTokenForm POSTs a form and decodes the token response.
func postTokenForm(ctx context.Context, tokenURL, label string, data url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create %s request: %w", label, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := oauthClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", label, err)
	}
	defer func() { _ = resp.Body.Close() }() // close error dropped

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", label, err)
	}
	var tr tokenResponse
	decodeErr := json.Unmarshal(body, &tr)
	if resp.StatusCode != http.StatusOK {
		// The body's OAuth reason is surfaced when it parses.
		e := &tokenEndpointError{label: label, status: resp.StatusCode}
		if decodeErr == nil && tr.Error != "" {
			e.code, e.detail = tr.Error, tr.errorDetail()
		}
		return nil, e
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("decode %s response: %w", label, decodeErr)
	}
	if tr.Error != "" {
		return nil, fmt.Errorf("%s error: %s", label, tr.errorDetail())
	}
	return &tr, nil
}

// errorDetail returns the OAuth error description, else its code.
func (tr *tokenResponse) errorDetail() string {
	if tr.ErrorDesc != "" {
		return tr.ErrorDesc
	}
	return tr.Error
}
