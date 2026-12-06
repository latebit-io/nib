// Package httporigin confines credentials and redirects to one origin.
package httporigin

import (
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

// MaxRedirects is how many redirects a request may follow.
const MaxRedirects = 10

// Of is an address's lowercase scheme and host, or "".
func Of(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" || strings.Contains(host, ":") {
		host = net.JoinHostPort(host, port) // brackets an IPv6 address
		host = strings.TrimSuffix(host, ":")
	}
	return scheme + "://" + host
}

// Page parses an http or https address with host.
func Page(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("address %q: %w", address, err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("%q is not a web address", address)
	}
	return u, nil
}

// CleartextWarning is the plain-http warning for address, or nil.
func CleartextWarning(address string) error {
	if !cleartext(address) {
		return nil
	}
	return fmt.Errorf("credentials go over plain http to %s; use https unless the network secures it", Of(address))
}

// cleartext reports plain http to a possibly remote host.
func cleartext(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	// An IP address is remote unless loopback or private.
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.IsLoopback() && !ip.IsPrivate()
	}
	return host != "localhost" && strings.Contains(host, ".")
}

// Loopback reports whether host names this machine.
func Loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// Client confines redirects and headers to address's origin.
func Client(address string, headers map[string]string) *http.Client {
	allowed := Of(address)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= MaxRedirects {
			return fmt.Errorf("stopped after %d redirects", MaxRedirects)
		}
		if got := Of(req.URL.String()); got != allowed {
			return fmt.Errorf("refusing a redirect from %s to %s: credentials stay with the server", allowed, got)
		}
		return nil
	}}
	if len(headers) > 0 {
		client.Transport = &headerTransport{origin: allowed, headers: headers}
	}
	return client
}

// headerTransport adds a server's configured headers to its own requests.
type headerTransport struct {
	origin  string
	headers map[string]string
}

// RoundTrip implements [http.RoundTripper].
func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if Of(req.URL.String()) == t.origin {
		req = req.Clone(req.Context()) // a RoundTripper must not change the caller's request
		for k, v := range t.headers {
			req.Header.Set(k, v)
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// envReference is a ${NAME} in a header value.
var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ReadsEnv returns the first header holding a ${NAME} reference.
func ReadsEnv(headers map[string]string) string {
	for _, key := range slices.Sorted(maps.Keys(headers)) {
		if envReference.MatchString(headers[key]) {
			return key
		}
	}
	return ""
}

// ExpandHeaders fills ${NAME} references from the environment; unset fails.
func ExpandHeaders(headers map[string]string) (map[string]string, error) {
	if len(headers) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(headers))
	for _, key := range slices.Sorted(maps.Keys(headers)) {
		var missing []string
		out[key] = envReference.ReplaceAllStringFunc(headers[key], func(ref string) string {
			name := ref[2 : len(ref)-1] // inside ${...}
			v, ok := os.LookupEnv(name)
			if !ok {
				missing = append(missing, name)
			}
			return v
		})
		if len(missing) > 0 {
			return nil, fmt.Errorf("header %s uses %s, which is not set", key, strings.Join(missing, ", "))
		}
	}
	return out, nil
}
