package translator

import (
	"testing"
)

func TestAntigravityEffortTier(t *testing.T) {
	cases := []struct {
		name  string
		model string
		body  string
		want  string
	}{
		{"model suffix wins over the body", "gemini-3.8-flash(low)", `{"reasoning_effort":"high"}`, "low"},
		{"reasoning_effort", "gemini-3.8-flash", `{"reasoning_effort":"high"}`, "high"},
		{"output_config effort", "gemini-3.8-flash", `{"output_config":{"effort":"low"}}`, "low"},
		{"reasoning object effort", "gemini-3.8-flash", `{"reasoning":{"effort":"medium"}}`, "medium"},
		{"xhigh folds onto high", "gemini-3.8-flash", `{"reasoning_effort":"xhigh"}`, "high"},
		{"minimal folds onto low", "gemini-3.8-flash", `{"reasoning_effort":"minimal"}`, "low"},
		{"large budget tokens read high", "gemini-3.8-flash", `{"thinking":{"budget_tokens":24576}}`, "high"},
		{"small budget tokens read low", "gemini-3.8-flash", `{"thinking":{"budget_tokens":2048}}`, "low"},
		{"mid budget tokens read medium", "gemini-3.8-flash", `{"thinking":{"budget_tokens":8192}}`, "medium"},
		{"effort beats budget tokens", "gemini-3.8-flash", `{"reasoning_effort":"low","thinking":{"budget_tokens":24576}}`, "low"},
		{"no tier requested", "gemini-3.8-flash", `{}`, ""},
		{"no body", "gemini-3.8-flash", "", ""},
		{"non-string effort ignored", "gemini-3.8-flash", `{"reasoning_effort":3}`, ""},
	}
	for _, tc := range cases {
		if got := AntigravityEffortTier(tc.model, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: AntigravityEffortTier(%q, %s) = %q, want %q", tc.name, tc.model, tc.body, got, tc.want)
		}
	}
}

// The tiered id a client's effort resolves to. Measured 2026-12-04: the 3.8
// family serves ONE backend id (`gemini-3.8-flash-tiered`) and the tier rides in
// generationConfig, while Gemini 4 Hydrogen still has one id per tier.
func TestAntigravityTieredModel(t *testing.T) {
	cases := []struct {
		name  string
		model string
		body  string
		want  string
	}{
		{"3.8 collapses every effort onto the tiered id", "gemini-3.8-flash", `{"reasoning_effort":"high"}`, "gemini-3.8-flash-tiered"},
		{"3.8 low", "gemini-3.8-flash", `{"reasoning_effort":"low"}`, "gemini-3.8-flash-tiered"},
		{"3.8 medium", "gemini-3.8-flash", `{"reasoning_effort":"medium"}`, "gemini-3.8-flash-tiered"},
		{"3.8 default", "gemini-3.8-flash", `{}`, "gemini-3.8-flash-tiered"},
		{"3.8 high via budget tokens", "gemini-3.8-flash", `{"thinking":{"budget_tokens":24576}}`, "gemini-3.8-flash-tiered"},
		{"3.8 model suffix", "gemini-3.8-flash(low)", `{"reasoning_effort":"high"}`, "gemini-3.8-flash-tiered"},
		{"3.8 retired per-tier id aliases onto the tiered id", "gemini-3.8-flash-high", `{}`, "gemini-3.8-flash-tiered"},
		{"3.8 unknown tier", "gemini-3.8-flash", `{"reasoning_effort":"turbo"}`, "gemini-3.8-flash-tiered"},
		{"hydrogen follows effort high", "gemini-4-hydrogen", `{"reasoning_effort":"high"}`, "gemini-4-hydrogen-high"},
		{"hydrogen follows effort low", "gemini-4-hydrogen", `{"reasoning_effort":"low"}`, "gemini-4-hydrogen-low"},
		{"hydrogen bare id is the medium tier", "gemini-4-hydrogen", `{}`, "gemini-4-hydrogen-medium"},
		{"hydrogen xhigh stays its own id", "gemini-4-hydrogen-xhigh", `{}`, "gemini-4-hydrogen-xhigh"},
		{"hydrogen xhigh effort reaches the xhigh id", "gemini-4-hydrogen", `{"reasoning_effort":"xhigh"}`, "gemini-4-hydrogen-xhigh"},
		{"hydrogen xhigh via output_config", "gemini-4-hydrogen", `{"output_config":{"effort":"xhigh"}}`, "gemini-4-hydrogen-xhigh"},
		{"3.8 has no xhigh id, so it stays tiered", "gemini-3.8-flash", `{"reasoning_effort":"xhigh"}`, "gemini-3.8-flash-tiered"},
		{"argon follows effort", "gemini-4-argon", `{"reasoning_effort":"low"}`, "gemini-4-argon-low"},
		{"carbon follows effort high", "gemini-4-carbon", `{"reasoning_effort":"high"}`, "gemini-4-carbon-high"},
		{"claude family follows effort", "claude-sonnet-5-5", `{"reasoning_effort":"low"}`, "claude-sonnet-5-5-low"},
		{"pro high resolves through its tiered row", "gemini-3.1-pro", `{"reasoning_effort":"high"}`, "gemini-pro-agent"},
		{"medium pro keeps the plain synonym mapping", "gemini-3.1-pro", `{"reasoning_effort":"medium"}`, "gemini-pro-agent"},
	}
	for _, tc := range cases {
		if got := AntigravityTieredModel(tc.model, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: AntigravityTieredModel(%q, %s) = %q, want %q", tc.name, tc.model, tc.body, got, tc.want)
		}
	}
}

// TestHydrogenSpeaksTheLevelDialect pins the rows that give the family a
// thinking config at all: without them a Hydrogen turn went out with no
// thinkingConfig, and the tier the catalog encodes could not take effect.
func TestHydrogenSpeaksTheLevelDialect(t *testing.T) {
	for _, id := range []string{
		"gemini-4-hydrogen-low", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-high",
		"gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-sonar",
		"gemini-4-hydrogen-tiered-high", "gemini-4-hydrogen-tiered-xhigh",
	} {
		dialect, known := AntigravityThinkingDialectFor(id)
		if !known {
			t.Errorf("%s has no shipped row, so its turn carries no thinkingConfig", id)
			continue
		}
		if dialect != antigravityThinkingLevel {
			t.Errorf("%s speaks %v, want the level dialect", id, dialect)
		}
		// MaxOutput 0 means "use the shared ceiling"; inventing a published
		// number for a family this table never captured would be a guess.
		if got := AntigravityMaxOutputTokens(id); got != 0 {
			t.Errorf("%s caps output at %d, want the shared ceiling", id, got)
		}
	}
}
