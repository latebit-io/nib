package parity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// authority issues certificates for one test.
type authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// newAuthority makes a root certificate that nothing trusts yet.
func newAuthority(t *testing.T) *authority {
	t.Helper()
	a := &authority{t: t}
	root := &x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, key := a.sign(root, time.Hour)
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	a.cert, a.key = cert, key
	return a
}

// sign completes cert, ending after left; a root signs itself.
func (a *authority) sign(cert *x509.Certificate, left time.Duration) ([]byte, *ecdsa.PrivateKey) {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	cert.Subject.CommonName = "nib parity"
	cert.NotBefore, cert.NotAfter = time.Now().Add(-2*time.Hour), time.Now().Add(left)
	parent, signer := a.cert, a.key
	if parent == nil {
		parent, signer = cert, key
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, parent, &key.PublicKey, signer)
	if err != nil {
		a.t.Fatal(err)
	}
	return der, key
}

// server issues a server certificate for host.
func (a *authority) server(host string, left time.Duration) tls.Certificate {
	a.t.Helper()
	der, key := a.sign(&x509.Certificate{
		DNSNames:    []string{host},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, left)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// file writes the root certificate as PEM, returning its path.
func (a *authority) file() string {
	a.t.Helper()
	path := filepath.Join(a.t.TempDir(), "root.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.cert.Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		a.t.Fatal(err)
	}
	return path
}

// TestSlice_TLS checks which certificates a request is sent to.
func TestSlice_TLS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		host    string
		left    time.Duration
		trusted bool
		sent    int
	}{
		{"trusted", "localhost", time.Hour, true, 1},
		{"untrusted", "localhost", time.Hour, false, 0},
		{"expired", "localhost", -time.Hour, true, 0},
		{"another host's", "example.com", time.Hour, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := newAuthority(t)
			var turns []turn
			if tc.sent > 0 {
				turns = append(turns, say("ok"))
			}
			m := newTLSModel(t, root.server(tc.host, tc.left), turns...)
			p := newProject(t, m).byName()
			if tc.trusted {
				p.env = append(p.env, "SSL_CERT_FILE="+root.file())
			}
			got := p.nib("-m", "go", "--output", "json").want(t, 1-tc.sent).report(t)
			if got.Success != (tc.sent > 0) {
				t.Errorf("result = %+v", got)
			}
			m.seen(tc.sent)
		})
	}
}

// TestSlice_CertificateFile checks when SSL_CERT_FILE must be usable.
func TestSlice_CertificateFile(t *testing.T) {
	t.Parallel()
	t.Run("not needed", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, newModel(t, say("ok")))
		p.env = append(p.env, "SSL_CERT_FILE=/nonexistent.pem")
		p.nib("-m", "go").want(t, 0)
	})
	for name, content := range map[string]string{"missing": "", "no certificate": "nothing here"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if isGo() {
				t.Skip("the Go binary reports it as an unknown authority, or not at all")
			}
			m := newTLSModel(t, newAuthority(t).server("localhost", time.Hour))
			p := newProject(t, m).byName()
			if content != "" {
				p.write("roots.pem", content)
			}
			p.env = append(p.env, "SSL_CERT_FILE="+filepath.Join(p.root, "roots.pem"))
			if got := p.nib("-m", "go").want(t, 2); !strings.Contains(got.stderr, "SSL_CERT_FILE") {
				t.Errorf("stderr = %q", got.stderr)
			}
		})
	}
}

// TestSlice_LookupUnderAnotherName checks lookups work whatever nib is called.
func TestSlice_LookupUnderAnotherName(t *testing.T) {
	t.Parallel()
	run := newProject(t, newModel(t, say("ok"))).byName().command("-m", "go")
	run.cmd.Args[0] = "no-such-program"
	run.launch()
	run.wait().want(t, 0)
}
