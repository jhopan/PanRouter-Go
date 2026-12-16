package oauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRefreshPerchUsesDataEdgeProxy(t *testing.T) {
	var sawToken bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/perch-terminal/cli-auth/config":
			_, _ = w.Write([]byte(`{"ok":true,"supabaseAnonKey":"anon"}`))
		case "/data-edge/auth/v1/token":
			sawToken = true
			if r.URL.Query().Get("grant_type") != "refresh_token" {
				t.Errorf("grant_type = %q", r.URL.Query().Get("grant_type"))
			}
			if got := r.Header.Get("apikey"); got != "anon" {
				t.Errorf("apikey = %q", got)
			}
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"refresh_token":"rt"`) {
				t.Errorf("body = %s", raw)
			}
			_, _ = w.Write([]byte(`{"access_token":"at2","refresh_token":"rt2","expires_in":3600}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	old := perchAppURL
	perchAppURL = srv.URL
	t.Cleanup(func() { perchAppURL = old })

	res, err := refreshPerch(context.Background(), &Params{
		Client:               srv.Client(),
		RefreshToken:         "rt",
		ProviderSpecificData: map[string]string{},
	})
	if err != nil {
		t.Fatalf("refreshPerch: %v", err)
	}
	if !sawToken {
		t.Fatal("token endpoint not called")
	}
	if res.AccessToken != "at2" || res.RefreshToken != "rt2" || res.ExpiresIn != 3600 {
		t.Errorf("result = %+v", res)
	}
}
