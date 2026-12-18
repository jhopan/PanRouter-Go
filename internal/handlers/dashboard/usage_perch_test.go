package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchPerchUsageParsesCreditsAndRollingCaps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/perchai/account" {
			t.Errorf("path = %q, want /api/perchai/account", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer perch-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{
			"ok":true,
			"session":{
				"planCode":"pilot","planName":"Pilot","workspaceId":"ws-1",
				"entitlements":[
					{"key":"usage.monthly_pt","value_json":{"limit":20000}},
					{"key":"usage.starter_rolling","value_json":{"weekly_usd":7.5,"five_hour_usd":3}}
				]
			},
			"usageMeter":{
				"weeklyPt":5,"monthlyUsd":0.0042,
				"roostRolling":{
					"window5hUsd":0,"window5hCapUsd":3,"window5hNextFreedAt":null,
					"window7dUsd":0.0042,"window7dCapUsd":7.5,"window7dNextFreedAt":"2026-12-21T14:15:00.000Z"
				}
			},
			"creditBalancePt":12,
			"creditsEnabled":true
		}`))
	}))
	defer srv.Close()

	got := fetchPerchUsage(context.Background(), map[string]any{
		"accessToken": "perch-token",
		"baseUrl":     srv.URL,
	})
	if got.message != "" {
		t.Fatalf("message = %q, want empty", got.message)
	}
	if got.plan != "Pilot" {
		t.Errorf("plan = %q, want Pilot", got.plan)
	}
	for _, name := range []string{"5-hour limit", "Weekly limit", "Points", "Credit balance"} {
		if _, ok := got.quotas[name]; !ok {
			t.Errorf("missing quota %q in %v", name, got.quotas)
		}
	}
	weekly, _ := got.quotas["Weekly limit"].(map[string]any)
	if used := usageNum(weekly["used"], -1); used < 0.004 || used > 0.005 {
		t.Errorf("Weekly limit used = %v, want ~0.0042", weekly["used"])
	}
	if total := usageNum(weekly["total"], 0); total != 7.5 {
		t.Errorf("Weekly limit total = %v, want 7.5", weekly["total"])
	}
	if reset := usageStr(weekly["resetAt"]); reset != "2026-12-21T14:15:00Z" {
		t.Errorf("Weekly limit resetAt = %q", reset)
	}
	points, _ := got.quotas["Points"].(map[string]any)
	if used, total := usageNum(points["used"], 0), usageNum(points["total"], 0); used != 5 || total != 20000 {
		t.Errorf("Points = %v/%v, want 5/20000", points["used"], points["total"])
	}
	credit, _ := got.quotas["Credit balance"].(map[string]any)
	if balance := usageNum(credit["total"], 0); balance != 12 {
		t.Errorf("Credit balance = %v, want 12", credit["total"])
	}
	if isCredit, _ := credit["isCreditBalance"].(bool); !isCredit {
		t.Errorf("Credit balance isCreditBalance = %v, want true", credit["isCreditBalance"])
	}
}
