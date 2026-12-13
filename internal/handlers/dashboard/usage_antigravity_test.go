package dashboard

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/proxy/oauth"
)

func TestFetchAntigravityDashboardWeekly_HundredScaleAndWindow(t *testing.T) {
	// Mock daily cloudcode server
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1internal:retrieveUserQuotaSummary" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{
				"groups": [
					{
						"displayName": "Gemini 4 Argon",
						"buckets": [
							{
								"bucketId": "gemini-argon-wtu-weekly",
								"displayName": "Gemini 4 Argon Weekly Limit",
								"window": "weekly",
								"remainingFraction": 0.98,
								"resetTime": "2026-10-23T09:42:31Z"
							}
						]
					},
					{
						"displayName": "Gemini Models",
						"buckets": [
							{
								"bucketId": "gemini-5h",
								"displayName": "Five Hour Window",
								"window": "5h",
								"remainingFraction": 0.85,
								"resetTime": "2026-10-10T15:00:00Z"
							},
							{
								"bucketId": "gemini-weekly",
								"displayName": "Weekly Window",
								"window": "weekly",
								"remainingFraction": 0.92,
								"resetTime": "2026-10-15T00:00:00Z"
							}
						]
					},
					{
						"displayName": "Claude and GPT Models",
						"buckets": [
							{
								"bucketId": "claude-5h",
								"displayName": "Five Hour Window",
								"window": "5h",
								"remainingFraction": 0.40,
								"resetTime": "2026-10-10T14:30:00Z"
							},
							{
								"bucketId": "claude-weekly",
								"displayName": "Weekly Window",
								"window": "weekly",
								"remainingFraction": 0.65,
								"resetTime": "2026-10-13T08:00:00Z"
							}
						]
					}
				]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	origDaily := antigravityDailyBaseURL
	antigravityDailyBaseURL = srv.URL
	defer func() { antigravityDailyBaseURL = origDaily }()

	weekly := fetchAntigravityDashboardWeekly(context.Background(), "mock-token", "mock-project")
	if len(weekly) != 6 {
		t.Fatalf("expected 6 weekly quota buckets, got %d: %v", len(weekly), weekly)
	}

	tests := []struct {
		key         string
		wantTotal   float64
		wantUsed    float64
		wantRemPct  float64
		wantWindow  string
		wantDisplay string
	}{
		{
			key:         "gemini_session",
			wantTotal:   100.0,
			wantUsed:    15.0,
			wantRemPct:  85.0,
			wantWindow:  "5h",
			wantDisplay: "Gemini (5h)",
		},
		{
			key:         "gemini_weekly",
			wantTotal:   100.0,
			wantUsed:    8.0,
			wantRemPct:  92.0,
			wantWindow:  "weekly",
			wantDisplay: "Gemini (Weekly)",
		},
		{
			key:         "claude_gpt_session",
			wantTotal:   100.0,
			wantUsed:    60.0,
			wantRemPct:  40.0,
			wantWindow:  "5h",
			wantDisplay: "Claude & GPT (5h)",
		},
		{
			key:         "claude_gpt_weekly",
			wantTotal:   100.0,
			wantUsed:    35.0,
			wantRemPct:  65.0,
			wantWindow:  "weekly",
			wantDisplay: "Claude & GPT (Weekly)",
		},
		{
			key:         "argon_weekly",
			wantTotal:   100.0,
			wantUsed:    2.0,
			wantRemPct:  98.0,
			wantWindow:  "weekly",
			wantDisplay: "Gemini 4 Argon (Weekly)",
		},
		{
			key:         "gemini_argon_weekly",
			wantTotal:   100.0,
			wantUsed:    2.0,
			wantRemPct:  98.0,
			wantWindow:  "weekly",
			wantDisplay: "Gemini 4 Argon (Weekly)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			raw, ok := weekly[tt.key]
			if !ok {
				t.Fatalf("missing key %s in result", tt.key)
			}
			m, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("key %s is not map[string]any: %v", tt.key, raw)
			}
			if total := m["total"]; total != tt.wantTotal {
				t.Errorf("total = %v, want %v", total, tt.wantTotal)
			}
			if used := m["used"]; used != tt.wantUsed {
				t.Errorf("used = %v, want %v", used, tt.wantUsed)
			}
			if rem := m["remainingPercentage"]; rem != tt.wantRemPct {
				t.Errorf("remainingPercentage = %v, want %v", rem, tt.wantRemPct)
			}
			if win := m["window"]; win != tt.wantWindow {
				t.Errorf("window = %v, want %v", win, tt.wantWindow)
			}
			if disp := m["displayName"]; disp != tt.wantDisplay {
				t.Errorf("displayName = %v, want %v", disp, tt.wantDisplay)
			}
		})
	}
}

// The panel branched on the tier id, so an account that was never onboarded
// (currentTier null) took the weekly path whose RPC refuses it with a license
// 403 — and the dashboard reported "Account active. No quota limits tracked"
// about an account that had 99% of its quota. These ids are the ones the live
// catalogue served with quotaInfo on 2026-12-08; the map must cover them or the
// paid branch shows nothing even when it runs.
func TestAntigravityImportantModelsCoversLiveCatalogue(t *testing.T) {
	live := []string{
		"gemini-2.5-flash", "gemini-2.5-flash-lite", "gemini-2.5-flash-thinking",
		"gemini-3-flash", "gemini-3.1-flash-image", "gemini-3.1-flash-lite",
		"gemini-3.5-flash-lite", "gemini-3.8-flash-tiered",
		"gemini-4-hydrogen-high", "gemini-4-hydrogen-low", "gemini-4-hydrogen-medium",
		"gemini-4-hydrogen-sonar", "gemini-4-hydrogen-tiered-high",
		"gemini-4-hydrogen-tiered-xhigh", "gemini-4-hydrogen-xhigh",
	}
	for _, id := range live {
		if !antigravityImportantModels[id] {
			t.Errorf("antigravityImportantModels[%q] = false, want true (live catalogue serves it)", id)
		}
	}
}

func TestAntigravityCatalogueHasModelQuota(t *testing.T) {
	tests := []struct {
		name string
		body map[string]any
		want bool
	}{
		{
			name: "quotaInfo on one model is enough",
			body: map[string]any{"models": map[string]any{
				"gemini-3.8-flash-tiered": map[string]any{
					"quotaInfo": map[string]any{"remainingFraction": 0.99},
				},
			}},
			want: true,
		},
		{
			name: "models without quotaInfo do not count",
			body: map[string]any{"models": map[string]any{
				"gemini-3.8-flash-tiered": map[string]any{"displayName": "Gemini 3.8"},
			}},
			want: false,
		},
		{name: "no models key", body: map[string]any{}, want: false},
		{name: "nil body", body: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := antigravityCatalogueHasModelQuota(tt.body); got != tt.want {
				t.Errorf("antigravityCatalogueHasModelQuota() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The dashboard showed "Account active. No quota limits tracked." for an account
// Google had flagged, and no verification link. loadCodeAssist answers 200 with
// ineligibleTiers while fetchAvailableModels still lists models with quotaInfo,
// so the verdict and the rows arrive on the SAME reading — the verdict must
// survive that success path. Measured shape, 2026-12-08.
func TestFetchAntigravityDashboardUsage_CarriesVerdictWithRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if got := r.Header.Get("X-Client-Name"); got != "" {
			t.Errorf("%s sent X-Client-Name=%q, want absent (Hub 2.32.1 capture)", r.URL.Path, got)
		}
		if got := r.Header.Get("X-Client-Version"); got != "" {
			t.Errorf("%s sent X-Client-Version=%q, want absent (Hub 2.32.1 capture)", r.URL.Path, got)
		}
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			rawReq, _ := io.ReadAll(r.Body)
			var lcaReq map[string]any
			if err := json.Unmarshal(rawReq, &lcaReq); err != nil {
				t.Fatalf("unmarshal loadCodeAssist body: %v", err)
			}
			if _, hasMode := lcaReq["mode"]; hasMode {
				t.Errorf("loadCodeAssist body carries legacy mode field: %s", rawReq)
			}
			meta, _ := lcaReq["metadata"].(map[string]any)
			if meta["ideType"] != "ANTIGRAVITY" || len(meta) != 1 {
				t.Errorf("loadCodeAssist metadata = %v, want {ideType: ANTIGRAVITY} only", meta)
			}
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{
				"ineligibleTiers": [{
					"reasonCode": "VALIDATION_REQUIRED",
					"reasonMessage": "Your current account is not eligible for Antigravity. Verify your account to continue.",
					"tierId": "free-tier",
					"validationUrlLinkText": "Verify your account",
					"validationUrl": "https://accounts.google.com/v3/signin/continue?plt=AKgnsbvEpVqKjyVbsV7sQ5bT9zVMohhB2R9zGk0c8H9Ps5iGj7bNC9efMYF"
				}],
				"allowedTiers": [{"id": "standard-tier", "name": "Antigravity", "isDefault": true}],
				"currentTier": null
			}`))
		case "/v1internal:fetchAvailableModels":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{
				"models": {
					"gemini-3.8-flash-tiered": {
						"displayName": "Gemini 3.8 Flash",
						"quotaInfo": {"remainingFraction": 0.9917376, "resetTime": "2026-12-13T02:28:23Z"}
					},
					"tab_flash_lite_preview": {
						"displayName": "Tab Flash Lite",
						"quotaInfo": {"remainingFraction": 1.0}
					}
				}
			}`))
		case "/v1internal:retrieveUserQuotaSummary":
			// The account is not onboarded, so this RPC answers 403 and adds
			// nothing — the rows have to come from the catalogue above.
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":403,"message":"You do not have a valid license of this product."}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origDash, origDaily := antigravityDashboardBaseURL, antigravityDailyBaseURL
	antigravityDashboardBaseURL, antigravityDailyBaseURL = srv.URL, srv.URL
	defer func() { antigravityDashboardBaseURL, antigravityDailyBaseURL = origDash, origDaily }()

	got := fetchAntigravityDashboardUsage(context.Background(), "mock-token", "aicode-consumers")

	if got.ineligible == nil {
		t.Fatalf("ineligible = nil, want the verdict Google sent alongside the rows (response %+v)", got)
	}
	if got.ineligible.Eligible {
		t.Errorf("Eligible = true, want false")
	}
	if got.ineligible.ReasonCode != "VALIDATION_REQUIRED" {
		t.Errorf("ReasonCode = %q, want VALIDATION_REQUIRED", got.ineligible.ReasonCode)
	}
	if got.ineligible.ValidationURL == "" {
		t.Errorf("ValidationURL is empty, want the link the badge copies")
	}
	if _, ok := got.quotas["gemini-3.8-flash-tiered"]; !ok {
		t.Errorf("quotas = %v, want the gemini-3.8-flash-tiered row from the catalogue", got.quotas)
	}
	if _, ok := got.quotas["tab_flash_lite_preview"]; ok {
		t.Errorf("quotas carries the internal tab model, want it filtered out")
	}

	out := got.toResponse()
	raw, ok := out["ineligible"].(map[string]any)
	if !ok {
		t.Fatalf("response ineligible = %#v, want a JSON object so the badge renders", out["ineligible"])
	}
	if raw["validationUrl"] == "" {
		t.Errorf("response validationUrl is empty, want the copyable link")
	}
}

// Usage reads, check-release, and OAuth credential refreshes for a connection
// bound to a proxy pool must route through that pool (here an edge relay) and
// never dial the provider directly from the host IP.
func TestHandleGetConnectionUsage_AndCheckRelease_RouteViaProxyPool(t *testing.T) {
	fastQuotaGate(t)

	var mu sync.Mutex
	var relayed []string
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := r.Header.Get("x-relay-target")
		path := r.Header.Get("x-relay-path")
		mu.Lock()
		relayed = append(relayed, target+path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "/oauth-refresh":
			w.Write([]byte(`{"access_token":"fresh-tok","expires_in":3600}`))
		case "/v1internal:loadCodeAssist":
			w.Write([]byte(`{"cloudaicompanionProject":"proj-1","currentTier":{"name":"Free"}}`))
		case "/v1internal:fetchAvailableModels":
			w.Write([]byte(`{"models":{"gemini-3.8-flash-tiered":{"quotaInfo":{"remainingFraction":0.75,"resetTime":"2026-12-20T00:00:00Z"}}}}`))
		case "/v1internal:retrieveUserQuotaSummary":
			w.Write([]byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.75,"resetTime":"2026-12-20T00:00:00Z"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(relaySrv.Close)

	prevDash, prevDaily := antigravityDashboardBaseURL, antigravityDailyBaseURL
	antigravityDashboardBaseURL = "https://cloudcode.example.invalid"
	antigravityDailyBaseURL = "https://daily-cloudcode.example.invalid"
	t.Cleanup(func() {
		antigravityDashboardBaseURL, antigravityDailyBaseURL = prevDash, prevDaily
	})

	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}

	pool, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name:     "cf-relay",
		ProxyURL: relaySrv.URL,
		Type:     "cloudflare",
	})
	if err != nil {
		t.Fatalf("InsertProxyPool: %v", err)
	}
	poolID, _ := pool["id"].(string)

	prevRefresher := oauth.Get("antigravity")
	oauth.Register("antigravity", func(ctx context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth.example.invalid/oauth-refresh", nil)
		if rerr != nil {
			return nil, rerr
		}
		resp, derr := p.Client.Do(req)
		if derr != nil {
			return nil, derr
		}
		defer resp.Body.Close()
		return &oauth.TokenResult{AccessToken: "fresh-tok", ExpiresIn: 3600}, nil
	})
	t.Cleanup(func() {
		if prevRefresher != nil {
			oauth.Register("antigravity", prevRefresher)
		} else {
			oauth.Unregister("antigravity")
		}
	})

	expiredAt := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	connData := `{"accessToken":"old-tok","refreshToken":"rt-1","expiresAt":"` + expiredAt + `","projectId":"proj-1","providerSpecificData":{"proxyPoolId":"` + poolID + `"}}`
	const connID = "ag-proxied-usage"
	if err := repo.CreateProviderConnectionFull(connID, "antigravity", "oauth", connID, nil, connData); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	router := setupTestRouter(repo)

	// 1. GET /api/usage/{id} -> refresh + all 3 Antigravity RPCs must go via relay.
	req := httptest.NewRequest(http.MethodGet, "/api/usage/"+connID, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/usage status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// 2. POST /api/usage/{id}/check-release -> must also go via relay.
	relReq := httptest.NewRequest(http.MethodPost, "/api/usage/"+connID+"/check-release", nil)
	relRec := httptest.NewRecorder()
	router.ServeHTTP(relRec, relReq)
	if relRec.Code != http.StatusOK {
		t.Fatalf("POST /check-release status = %d, want 200: %s", relRec.Code, relRec.Body.String())
	}

	mu.Lock()
	got := append([]string(nil), relayed...)
	mu.Unlock()
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		"https://oauth.example.invalid/oauth-refresh",
		"https://cloudcode.example.invalid/v1internal:loadCodeAssist",
		"https://daily-cloudcode.example.invalid/v1internal:fetchAvailableModels",
		"https://daily-cloudcode.example.invalid/v1internal:retrieveUserQuotaSummary",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("relayed calls missing %q; got:\n%s", want, joined)
		}
	}
	if len(got) < 7 {
		t.Errorf("expected refresh (1) + usage (3) + check-release (3) = 7 relayed calls, got %d: %v", len(got), got)
	}

	// 3. Inactive bound pool must refuse instead of leaking the direct host IP.
	if _, err := repo.RawDB().Exec(`UPDATE proxyPools SET isActive = 0 WHERE id = ?`, poolID); err != nil {
		t.Fatalf("deactivate pool: %v", err)
	}
	// Invalidate pool cache by using a different connection bound to the inactive pool.
	inactivePool, err := repo.InsertProxyPool(db.ProxyPoolData{Name: "dead-pool", ProxyURL: relaySrv.URL, Type: "cloudflare"})
	if err != nil {
		t.Fatalf("InsertProxyPool 2: %v", err)
	}
	deadID, _ := inactivePool["id"].(string)
	if _, err := repo.RawDB().Exec(`UPDATE proxyPools SET isActive = 0 WHERE id = ?`, deadID); err != nil {
		t.Fatalf("deactivate pool 2: %v", err)
	}
	const connDeadID = "ag-dead-pool"
	if err := repo.CreateProviderConnectionFull(connDeadID, "antigravity", "oauth", connDeadID, nil,
		`{"accessToken":"tok","projectId":"proj-1","providerSpecificData":{"proxyPoolId":"`+deadID+`"}}`); err != nil {
		t.Fatalf("seed dead pool conn: %v", err)
	}
	before := len(got)
	deadReq := httptest.NewRequest(http.MethodGet, "/api/usage/"+connDeadID, nil)
	deadRec := httptest.NewRecorder()
	router.ServeHTTP(deadRec, deadReq)
	if deadRec.Code != http.StatusOK {
		t.Fatalf("dead pool usage status = %d, want 200", deadRec.Code)
	}
	if !strings.Contains(deadRec.Body.String(), "Proxy unavailable:") {
		t.Errorf("expected Proxy unavailable message, got %s", deadRec.Body.String())
	}
	mu.Lock()
	after := len(relayed)
	mu.Unlock()
	if after != before {
		t.Errorf("inactive pool leaked %d upstream call(s)", after-before)
	}
}

// TestCheckReleaseClearsTheAntigravityQuotaCache pins what the dashboard's
// "check & release" has to undo: the in-memory quota/roster/strike rows the
// selector logs as "quota cache". A healthy live read that leaves those rows
// behind reports success on the button while the account stays parked until
// its reset date.
func TestCheckReleaseClearsTheAntigravityQuotaCache(t *testing.T) {
	fastQuotaGate(t)
	chat.ClearAntigravityQuotaCache()
	t.Cleanup(chat.ClearAntigravityQuotaCache)
	chat.ClearAntigravityIneligibleCache()
	t.Cleanup(chat.ClearAntigravityIneligibleCache)

	// Healthy account: no ineligibleTiers, quota reported, no error message.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-1","allowedTiers":[{"id":"standard-tier","isDefault":true}],"currentTier":{"name":"Free"}}`))
		case "/v1internal:fetchAvailableModels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"models":{"gemini-3.8-flash-tiered":{"displayName":"Gemini 3.8 Flash","quotaInfo":{"remainingFraction":0.75,"resetTime":"2026-12-20T00:00:00Z"}}}}`))
		case "/v1internal:retrieveUserQuotaSummary":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.75,"resetTime":"2026-12-20T00:00:00Z"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	prevDash, prevDaily := antigravityDashboardBaseURL, antigravityDailyBaseURL
	antigravityDashboardBaseURL, antigravityDailyBaseURL = srv.URL, srv.URL
	t.Cleanup(func() {
		antigravityDashboardBaseURL, antigravityDailyBaseURL = prevDash, prevDaily
	})

	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)

	const connID = "ag-cache-release"
	const model = "gemini-3.8-flash-tiered"
	if err := repo.CreateProviderConnectionFull(
		connID, "antigravity", "oauth", connID, nil, `{"accessToken":"tok","projectId":"proj-1"}`,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	// Park the account the way a spent-bucket reading does.
	chat.BlockAntigravityModelUntil(connID, model, time.Now().UTC().Add(48*time.Hour))
	if !chat.IsAntigravityModelBlocked(connID, model) {
		t.Fatal("precondition: the account should be parked in the quota cache")
	}

	router := setupTestRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/usage/"+connID+"/check-release", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("check-release status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"released":true`) {
		t.Fatalf("check-release did not release a healthy account: %s", rec.Body.String())
	}
	if chat.IsAntigravityModelBlocked(connID, model) {
		t.Error("the quota cache still parks the account after a healthy check & release")
	}
}
