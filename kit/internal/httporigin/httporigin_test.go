package httporigin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClient_KeepsHeadersAndRedirectsOnOrigin(t *testing.T) {
	var got []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, "other:"+r.Header.Get("Authorization"))
	}))
	defer other.Close()
	var own *httptest.Server
	own = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, "own:"+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, own.URL+"/done", http.StatusFound)
		case "/away":
			http.Redirect(w, r, other.URL+"/", http.StatusFound)
		}
	}))
	defer own.Close()
	c := Client(own.URL, map[string]string{"Authorization": "Bearer t"})
	for _, path := range []string{"/same", "/away"} {
		resp, err := c.Get(own.URL + path)
		if err == nil {
			if cerr := resp.Body.Close(); cerr != nil {
				t.Error(cerr)
			}
		}
		if (err == nil) != (path == "/same") {
			t.Errorf("%s: err = %v", path, err)
		}
	}
	resp, err := c.Get(other.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Error(err)
	}
	if want := "own:Bearer t|own:Bearer t|own:Bearer t|other:"; strings.Join(got, "|") != want {
		t.Errorf("requests %q; want %q", got, want)
	}
}

func TestExpandHeaders(t *testing.T) {
	t.Setenv("NIB_TEST_HTTPORIGIN", "v")
	headers := map[string]string{"B": "x ${NIB_TEST_HTTPORIGIN}", "A": "$plain"}
	if got, err := ExpandHeaders(headers); err != nil || got["B"] != "x v" || got["A"] != "$plain" {
		t.Errorf("expand = %v, %v", got, err)
	}
	if key := ReadsEnv(headers); key != "B" {
		t.Errorf("ReadsEnv = %q; want B", key)
	}
	if _, err := ExpandHeaders(map[string]string{"A": "${NIB_TEST_HTTPORIGIN_UNSET}"}); err == nil {
		t.Error("an unset variable was accepted")
	}
}

func TestOf(t *testing.T) {
	for address, want := range map[string]string{
		"https://Peer.Example/x":       "https://peer.example",
		"https://peer.example:443/rpc": "https://peer.example",
		"http://peer.example:80/":      "http://peer.example",
		"https://peer.example:8443/":   "https://peer.example:8443",
		"http://peer.example:443/":     "http://peer.example:443",
		"http://[::1]:80/":             "http://[::1]",
		"http://[::1]:8080/":           "http://[::1]:8080",
	} {
		if got := Of(address); got != want {
			t.Errorf("Of(%s) = %s; want %s", address, got, want)
		}
	}
}

// TestCleartextWarning keeps the cases of ai/llmconfig's TestCleartext:
// the two rules are copies, one per module.
func TestCleartextWarning(t *testing.T) {
	for address, want := range map[string]bool{
		"https://mcp.example/": false, "http://127.0.0.1:9/": false, "http://localhost/": false, "http://[::1]/": false,
		"http://10.0.0.7/": false, "http://tools/": false, "http://[fd00::5]/": false, "http://[::ffff:127.0.0.1]/": false,
		"http://mcp.example/": true, "http://litellm-api.litellm/": true, "http://8.8.8.8/": true,
		"http://[2606:4700:4700::1111]/": true, "http://[fe80::1%25en0]:8000/": true,
	} {
		if got := CleartextWarning(address) != nil; got != want {
			t.Errorf("CleartextWarning(%s) warns = %v; want %v", address, got, want)
		}
	}
}
