package providers

import "testing"

// TestIsDiscoverableAntigravityModel_RejectsWhatTheLaneWillNotServe pins the
// filter the picker depends on. Measured 2026-12-06 against the live catalogue:
// `claude-sonnet-4-6` and `claude-opus-4-6-thinking` are gone (404), and every
// unusable family is published with a `-disabled` suffix (both Claude 5.5 ids,
// Gemini 4 Carbon, Gemini 4 Neon). An id the lane refuses must not be offered.
func TestIsDiscoverableAntigravityModel_RejectsWhatTheLaneWillNotServe(t *testing.T) {
	tests := []struct {
		id   string
		want bool
	}{
		// Served today.
		{"gemini-3.8-flash-tiered", true},
		{"gemini-4-hydrogen-high", true},
		// Deleted from the catalogue.
		{"claude-sonnet-4-6", false},
		{"claude-opus-4-6-thinking", false},
		// Published as disabled.
		{"claude-sonnet-5-5-disabled", false},
		{"claude-opus-5-5-disabled", false},
		{"gemini-4-carbon-disabled", false},
		{"gemini-4-neon-disabled", false},
		// Still non-chat by name, and the internal slots stay out.
		{"gemini-3.1-flash-image", false},
		{"tab_flash_lite_preview", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsDiscoverableAntigravityModel(tt.id); got != tt.want {
			t.Errorf("IsDiscoverableAntigravityModel(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

// TestAntigravityRegistryDropsTheDeadClaudeFamily guards the other half: the
// static catalogue must not offer an id the lane cannot serve, because the picker
// reads the registry and the parity test only checks one direction.
func TestAntigravityRegistryDropsTheDeadClaudeFamily(t *testing.T) {
	for _, provider := range []string{"ag", "antigravity"} {
		for _, id := range GetProviderModels(provider) {
			if len(id) >= 7 && id[:7] == "claude-" {
				t.Errorf("%s still offers %s, which the lane answers 404 for", provider, id)
			}
		}
	}
}
