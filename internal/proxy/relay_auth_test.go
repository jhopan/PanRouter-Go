package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRelayTransportWithToken_SendsOnlyConfiguredToken(t *testing.T) {
	var gotAuth string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("x-relay-auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer relay.Close()

	do := func(token, callerAuth string) string {
		gotAuth = ""
		client := &http.Client{Transport: RelayTransportWithToken(relay.URL, token, http.DefaultTransport)}
		req, err := http.NewRequest(http.MethodPost, "https://api.agnes.test/v1/chat", nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		if callerAuth != "" {
			req.Header.Set("x-relay-auth", callerAuth)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("relay request: %v", err)
		}
		_ = resp.Body.Close()
		return gotAuth
	}

	if got := do("pool-token", ""); got != "pool-token" {
		t.Errorf("x-relay-auth = %q, want pool-token", got)
	}
	if got := do("", ""); got != "" {
		t.Errorf("x-relay-auth = %q, want empty when pool has no token", got)
	}
	if got := do("", "caller-token"); got != "" {
		t.Errorf("caller-supplied x-relay-auth leaked: %q", got)
	}
}

type captureRoundTripper struct {
	req *http.Request
}

func (c *captureRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.req = req
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestWithProxyRelayAuth_OnlyAddsToPlainHTTPAndStripsOnHTTPS(t *testing.T) {
	base := &captureRoundTripper{}
	tr := WithProxyRelayAuth(base, "secret-token")

	httpReq, _ := http.NewRequest(http.MethodGet, "http://api.agnes.test/v1", nil)
	if _, err := tr.RoundTrip(httpReq); err != nil {
		t.Fatalf("http round trip: %v", err)
	}
	if got := base.req.Header.Get("x-relay-auth"); got != "secret-token" {
		t.Errorf("plain HTTP x-relay-auth = %q, want secret-token", got)
	}

	httpsReq, _ := http.NewRequest(http.MethodGet, "https://api.agnes.test/v1", nil)
	httpsReq.Header.Set("x-relay-auth", "caller-token")
	if _, err := tr.RoundTrip(httpsReq); err != nil {
		t.Fatalf("https round trip: %v", err)
	}
	if got := base.req.Header.Get("x-relay-auth"); got != "" {
		t.Errorf("HTTPS request carries x-relay-auth = %q, want stripped", got)
	}
}

func TestNewSafeTransportForProxyWithToken_SetsConnectHeader(t *testing.T) {
	var gotAuth string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			gotAuth = r.Header.Get("x-relay-auth")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxySrv.Close()

	tr := NewSafeTransportForProxyWithToken(proxySrv.URL, "connect-token")
	client := &http.Client{Transport: tr}
	req, _ := http.NewRequest(http.MethodGet, "https://api.agnes.test/v1", nil)
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("expected the refused CONNECT to surface as an error")
	}
	if gotAuth != "connect-token" {
		t.Errorf("CONNECT x-relay-auth = %q, want connect-token", gotAuth)
	}
}

func TestRelayTransportWithToken_401And403StrictNeverFallbackDirect(t *testing.T) {
	var directHits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"relay auth rejected"}`))
		}))
		client := ForbidDirectReplay(&http.Client{
			Transport: RelayTransportWithToken(relay.URL, "bad-token", http.DefaultTransport),
		})
		resp, err := DoRequest(context.Background(), client, http.MethodPost, upstream.URL+"/v1/chat", nil, []byte(`{}`))
		relay.Close()
		if resp != nil {
			_ = resp.Body.Close()
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != status {
			t.Fatalf("status %d: err = %v, want *UpstreamError(%d)", status, err, status)
		}
		if strings.Contains(err.Error(), "bad-token") {
			t.Errorf("error leaked token: %v", err)
		}
	}
	if directHits != 0 {
		t.Errorf("direct fallback hit upstream %d times, want 0", directHits)
	}
}

func TestHTTPProxyConnect_401And403StrictRefusesDirectFallback(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodConnect {
				w.WriteHeader(status)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		tr := WithProxyRelayAuth(NewSafeTransportForProxyWithToken(proxySrv.URL, "bad-connect-token"), "bad-connect-token")
		client := ForbidDirectReplay(&http.Client{Transport: tr})
		if !proxiesViaAssignment(client) {
			t.Fatal("proxiesViaAssignment = false for wrapped proxy auth transport")
		}
		if got := proxyURLFor(client); got != proxySrv.URL {
			t.Fatalf("proxyURLFor = %q, want %q", got, proxySrv.URL)
		}
		resp, err := DoRequest(context.Background(), client, http.MethodPost, "https://api.agnes.test/v1/chat", nil, []byte(`{}`))
		proxySrv.Close()
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrStrictProxyRequired) {
			t.Fatalf("status %d: err = %v, want ErrStrictProxyRequired", status, err)
		}
		if strings.Contains(err.Error(), "bad-connect-token") {
			t.Errorf("error leaked token: %v", err)
		}
	}
}
