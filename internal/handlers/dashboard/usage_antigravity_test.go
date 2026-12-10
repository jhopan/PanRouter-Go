package dashboard

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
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
