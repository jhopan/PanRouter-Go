package translator

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"panrouter/proxy/internal/log"
)

// maxAntigravityOutputTokens caps generationConfig.maxOutputTokens. Google's
// Antigravity backend rejects larger values, and the shipped Hub sends exactly
// this figure on the agent path (open-sse/executors/antigravity.js
// MAX_ANTIGRAVITY_OUTPUT_TOKENS, captured 2026-11-15). The port capped at 64000
// — capabilities.js's *default* maxOutput, not the 65536 the Gemini 3/4 pattern
// rows and the Hub both use — so a legitimate 65536 request was silently
// trimmed by 1536 tokens.
const maxAntigravityOutputTokens = 65536

// thinkingHeadroomTokens is added on top of thinkingBudget when ensuring
// maxOutputTokens strictly exceeds it (parity across chat and image paths).
const thinkingHeadroomTokens = 8192

// antigravityFunctionNameRe is the tail Gemini accepts after the first
// character: everything outside [a-zA-Z0-9_.:-] is replaced, and the name is
// truncated to 64 bytes in total.
var antigravityFunctionNameRe = regexp.MustCompile(`[^a-zA-Z0-9_.:\-]`)

// antigravityFunctionNameStartRe is the first character Gemini accepts.
var antigravityFunctionNameStartRe = regexp.MustCompile(`^[a-zA-Z_]`)

// antigravityFunctionNameMaxLen caps a function name at the 64 bytes Google
// documents ([a-zA-Z_][a-zA-Z0-9_.:-]{0,63}).
const antigravityFunctionNameMaxLen = 64

// SanitizeFunctionName makes a client tool name acceptable to generateContent,
// which rejects the whole request when one declaration is not a valid function
// name (open-sse/executors/antigravity.js sanitizeFunctionName).
//
// The result of this function — not the caller's name, and not the caller's
// name with the cloak suffix — is what the backend echoes back on a
// functionCall, so it is also the key the decloak map must hold
// (CloakAntigravityRequest registers the sanitised name).
func SanitizeFunctionName(name string) string {
	if name == "" {
		return "_unknown"
	}
	s := antigravityFunctionNameRe.ReplaceAllString(name, "_")
	if !antigravityFunctionNameStartRe.MatchString(s) {
		s = "_" + s
	}
	if len(s) > antigravityFunctionNameMaxLen {
		s = s[:antigravityFunctionNameMaxLen]
	}
	return s
}

// antigravityRequestBlacklist are fields Google generateContent rejects when
// present at the request root (thinking/reasoning fields set by upstream clients).
var antigravityRequestBlacklist = []string{
	"output_config",
	"thinking",
	"reasoning_effort",
	"reasoning",
	"enable_thinking",
	"thinking_budget",
	"thinkingConfig",
}

// AntigravityRequest is the wrapper format for Antigravity API.
// RequestType is omitempty: PR decolua/9router#3986 showed Google's Cloud Code
// endpoint enforces a tiny separate quota bucket whenever requestType="agent"
// is present, causing false 429 RESOURCE_EXHAUSTED on OMP harness payloads
// even with quota remaining. So the agent path omits the field entirely.
type AntigravityRequest struct {
	Project     string         `json:"project"`
	Model       string         `json:"model"`
	UserAgent   string         `json:"userAgent"`
	RequestType string         `json:"requestType,omitempty"`
	RequestID   string         `json:"requestId"`
	Request     jsontext.Value `json:"request"`
}

// CloakAntigravityRequest keeps the caller's actual tool contract on the agent
// wire. The name remains for compatibility, but the old behaviour is gone:
// live Hub/CLI captures carry their real tools (16 and 12 respectively), not a
// padded fake IDE inventory, and valid caller names are not rewritten to `_ide`.
//
// Only transformations Gemini itself requires remain: declarations are flattened
// into one group, duplicate/invalid names are normalised, schemas are cleaned,
// and functionCall/functionResponse history receives the same normalised name.
// The Hub writes VALIDATED whenever it has declarations.
func CloakAntigravityRequest(req *GeminiRequest, _ string) (*GeminiRequest, map[string]string) {
	if req == nil {
		return nil, nil
	}
	toolNameMap := make(map[string]string)
	if len(req.Tools) == 0 {
		return req, toolNameMap
	}

	seen := make(map[string]struct{})
	decls := make([]GeminiFunctionDecl, 0)
	for _, group := range req.Tools {
		for _, decl := range group.FunctionDeclarations {
			original := decl.Name
			decl.Name = SanitizeFunctionName(decl.Name)
			if _, exists := seen[decl.Name]; exists {
				continue
			}
			seen[decl.Name] = struct{}{}
			if decl.Name != original {
				toolNameMap[decl.Name] = original
			}
			if decl.Parameters != nil {
				if raw, err := json.Marshal(decl.Parameters, json.Deterministic(true)); err == nil {
					cleaned := CleanParametersSchema(raw)
					var parameters any
					if json.Unmarshal(cleaned, &parameters) == nil {
						decl.Parameters = parameters
					}
				}
			}
			decls = append(decls, decl)
		}
	}

	res := *req
	if len(decls) == 0 {
		res.Tools = nil
		res.ToolConfig = nil
		return &res, toolNameMap
	}
	res.Tools = []GeminiTool{{FunctionDeclarations: decls}}
	res.ToolConfig = map[string]any{
		"functionCallingConfig": map[string]any{"mode": "VALIDATED"},
	}
	contents := make([]GeminiContent, len(req.Contents))
	for i, content := range req.Contents {
		parts := make([]GeminiPart, len(content.Parts))
		for j, part := range content.Parts {
			parts[j] = part
			if part.FunctionCall != nil {
				call := *part.FunctionCall
				call.Name = SanitizeFunctionName(call.Name)
				parts[j].FunctionCall = &call
			}
			if part.FunctionResponse != nil {
				response := *part.FunctionResponse
				response.Name = SanitizeFunctionName(response.Name)
				parts[j].FunctionResponse = &response
			}
		}
		contents[i] = GeminiContent{Role: content.Role, Parts: parts}
	}
	res.Contents = contents
	return &res, toolNameMap
}

// UncloakToolName restores the original tool name from a legacy cloaked name.
// Response translators outside the Antigravity agent lane still consume those
// aliases, so this compatibility decode stays global. The Hub agent request path
// no longer manufactures either form.
func UncloakToolName(name string, toolMap map[string]string) string {
	if toolMap != nil {
		if original, ok := toolMap[name]; ok {
			return original
		}
	}
	name = strings.TrimPrefix(name, "proxy_")
	if strings.HasSuffix(name, "_ide") {
		return strings.TrimSuffix(name, "_ide")
	}
	return name
}

// Competitive prompt phrases that cause Antigravity to reject requests with 429.
var competitivePromptBlacklist = []string{
	"You are a Claude agent, built on Anthropic's Claude Agent SDK.",
	"You are a Claude agent, built on Anthropic's Claude Agent SDK",
	"Anthropic's Claude Agent SDK",
}

// Harness tag patterns that trigger false 429 RESOURCE_EXHAUSTED rejections on
// the Antigravity gateway (parity with decolua/9router PR #3987). OMP-family
// harnesses inject these XML markers in system text; normalizing them to
// neutral tags keeps instruction bodies intact while bypassing the filter.
var (
	harnessTagSystemConventions = regexp.MustCompile(`(?i)<(/?)system[-_]conventions>`)
	harnessTagSystemDirective   = regexp.MustCompile(`(?i)<(/?)system[-_]directive>`)
	harnessTagCritical          = regexp.MustCompile(`(?i)<(/?)critical>`)
	harnessBrandOMPFull         = regexp.MustCompile(`(?i)Oh My Pi coding harness`)
	harnessBrandOMP             = regexp.MustCompile(`(?i)Oh My Pi`)
	harnessBrandOMPVariants     = regexp.MustCompile(`(?i)oh[-_ ]my[-_ ]pi`)
	harnessBrandOMPLive         = regexp.MustCompile(`(?i)omp Live`)
	harnessBrandOMPAgent        = regexp.MustCompile(`(?i)\bomp[-_ ]agent\b|\bomp\s+live\b`)
	claudeBillingHeaderRegex    = regexp.MustCompile(`(?im)^x-anthropic-billing-header:[^\n]*(?:\r?\n)*`)
	// antigravityOpenCodeRegex matches the literal `opencode` provider
	// identifier upstream rewrites in the system instruction. Upstream's rule
	// is unbounded and case-insensitive, so `opencode-zen` and
	// `.config/opencode/` are rewritten too (parity with decolua/9router
	// open-sse/config/appConstants.js:194).
	antigravityOpenCodeRegex = regexp.MustCompile(`(?i)opencode`)
	// hermesIdentityRegex matches every Hermes identity variant upstream
	// rewrites, and the whole match is replaced by a neutral sentence. The
	// legacy rule only matched one exact phrasing, so the other variants
	// reached the Antigravity backend with the fingerprint intact and could
	// trigger a fake 429 RESOURCE_EXHAUSTED (parity with decolua/9router
	// commit a61fc6a0).
	//
	// The upstream expression is transliterated exactly, including the
	// literal single space in "Nous Research" — upstream does not accept
	// other whitespace between the two words, and a port that accepted more
	// would rewrite phrasings upstream leaves alone.
	hermesIdentityRegex = regexp.MustCompile(`(?i)You are Hermes(?: Agent)?(?:,\s*(?:an intelligent AI assistant|an AI assistant|an AI agent))?(?:,?\s*(?:built|created)\s+by\s+Nous Research)?\.`)
	// ompIdentityRegex matches OMP (Oh My Pi) harness identity sentences.
	ompIdentityRegex = regexp.MustCompile(`(?i)You are (?:Oh My Pi|OMP|omp[-_ ]agent)[^.\n]*\.?`)
	// The Hermes rows below are the system-prompt lines that make the backend
	// answer a detail-free 429 RESOURCE_EXHAUSTED while the account still has
	// quota. They are literal because the filter matches phrasing, not intent:
	// the bodies are kept and only the fingerprinted sentence changes.
	//
	// Measured live on one account and gemini-3.8-flash-high (2026-11-20),
	// ~100 KB system prompt, one line varying:
	//
	//	clean prompt                                              -> 200
	//	"<!-- End Hermes runtime environment -->"                 -> 429
	//	"# Google model operational directives"                   -> 429
	//	"When the user asks you to build, run, or verify ..."     -> 429
	//	"For help with Hermes Agent itself ..."                   -> 200 (left alone: no trigger observed)
	//
	// The remaining rows follow 9router PR #5745, whose bisect over a real
	// Hermes Agent v0.23.1 prompt found the same sentences on its accounts.
	// A row costs nothing when the text does not carry it, and the dashboard's
	// own connection test never sends a caller system prompt — which is why
	// that test answered 200 for the same account at the same time.
	hermesRuntimeEndMark = regexp.MustCompile(`(?i)<!--\s*End Hermes runtime environment\s*-->`)
	hermesOpsHeaderRegex = regexp.MustCompile(`(?im)^#\s*Google model operational directives\s*$`)
	hermesArtifactLine   = regexp.MustCompile(`(?i)When the user asks you to build, run, or verify something, the deliverable is a working artifact backed by real tool output[^.\n]*\.?`)
	hermesSteeringLine   = regexp.MustCompile(`(?i)Mid-turn, the user can steer you: Hermes delivers their message[^.\n]*\.`)
	// hermesBlockerLine is the single line that reproduced the 429 on its own
	// during the 2026-11-20 bisect: eleven other Hermes lines answered 200 as
	// the only system text, this one refused every account in the pool.
	hermesBlockerLine = regexp.MustCompile(`(?i)Reporting a blocker honestly is always better than inventing a result\.`)
	// hermesHelpLine is the block Hermes adds so the model can explain its own
	// features. It names the harness and points at its documentation site, which
	// is the same class of fingerprint as the rows above. Measured 200 on its own
	// on 2026-11-20, so this row rests on the upstream report (decolua/9router
	// PR #5745 lists it among the lines that answered 429 for that reporter) and
	// on the fact that a fingerprint which passes alone can still contribute in a
	// full prompt — the identity paragraph behaved exactly that way.
	hermesHelpLine = regexp.MustCompile(`(?i)For help with Hermes Agent itself`)
	// hermesDocsURL is the documentation link the same block carries. Rewritten
	// together with the sentence: leaving the URL behind would keep the harness
	// name in the text even after the sentence around it changed.
	hermesDocsURL = regexp.MustCompile(`(?i)https?://hermes-agent\.nousresearch\.com/docs`)
	// openClawIdentitySentence is OpenClaw's own opening line. Upstream added the
	// row because the sentence alone made the backend answer a fake 429 while
	// the account had quota (decolua/9router c779db2b, "rewrite OpenClaw prompt
	// header"): it is the same class as the Hermes rows above.
	openClawIdentitySentence = regexp.MustCompile(`(?i)You are a personal assistant running inside OpenClaw\.`)
	// hermesIdentityParagraph matches the identity paragraph Hermes opens its cached
	// system prompt with — SOUL.md, or the built-in fallback in
	// agent/prompt_builder.py when that file is absent.
	//
	// Measured 2026-11-20 on one account, gemini-3.8-flash-high, with Hermes'
	// own tool declarations:
	//
	//	"You are Hermes Agent."                          -> 200
	//	"You are Hermes Agent, built by Nous Research."  -> 200
	//	"…Be direct:"                                    -> 200
	//	"match the length of your reply to the weight …" -> 200
	//	both sentences together                          -> 429
	//
	// No single sentence is the fingerprint, which is why the one-sentence rows
	// never closed this case: the filter decides on the opening block, and a
	// rewrite that leaves the block recognisable leaves the refusal in place.
	// The whole paragraph is replaced, keeping its operative instruction —
	// directness, answer sizing, no ceremony — in neutral wording.
	hermesIdentityParagraph = regexp.MustCompile(`(?is)You are Hermes Agent, built by Nous Research\.[^\n]*`)
	// hermesIdentityNeutral keeps the paragraph's operative instruction — be
	// direct, size the answer to the ask, report finished work briefly, no
	// ceremony — without the identity the filter keys on.
	hermesIdentityNeutral = "You are an AI assistant. Keep answers proportional to the question: a short " +
		"question gets a short reply, and finished work gets a brief report of what changed and what is left. " +
		"No filler, no restating the request, no narrating tool calls the user can see. " +
		"Plain claims over adjectives; when unsure, say so plainly. " +
		"Agree because it is right, not because the user said it. " +
		"Give depth when the user asks for detail or the stakes demand it."
	// claudeCodeIdentityRegex matches the sentence Anthropic's Claude Code
	// prepends to its own system prompt.
	claudeCodeIdentityRegex = regexp.MustCompile(`(?i)you are claude code[^.\n]*\.?`)
)

// normalizeHarnessMarkers neutralizes harness fingerprint tags in system text.
// Bodies are preserved; only the marker names change.
func normalizeHarnessMarkers(text string) string {
	text = harnessTagSystemConventions.ReplaceAllString(text, "<${1}conventions>")
	text = harnessTagSystemDirective.ReplaceAllString(text, "<${1}instructions>")
	text = harnessTagCritical.ReplaceAllString(text, "<${1}important>")
	text = harnessBrandOMPFull.ReplaceAllString(text, "AI coding assistant")
	text = harnessBrandOMPVariants.ReplaceAllString(text, "coding assistant")
	text = harnessBrandOMP.ReplaceAllString(text, "coding assistant")
	text = harnessBrandOMPAgent.ReplaceAllString(text, "coding assistant live")
	text = harnessBrandOMPLive.ReplaceAllString(text, "coding assistant live")
	return text
}

func rewriteCompetingBranding(text string) string {
	return rewriteBrandingText(text, true)
}

// rewriteAntigravityBrand rewrites the literal `opencode` provider
// identifier to `antigravity`, matching upstream's fourth row of
// ANTIGRAVITY_PROMPT_REWRITES (decolua/9router
// open-sse/config/appConstants.js:194). Upstream's replacement preserves the
// three capitalisations it names and lowercases everything else.
func rewriteAntigravityBrand(text string) string {
	return antigravityOpenCodeRegex.ReplaceAllStringFunc(text, func(m string) string {
		switch m {
		case "OpenCode":
			return "Antigravity"
		case "OPENCODE":
			return "ANTIGRAVITY"
		default:
			return "antigravity"
		}
	})
}

// rewriteBrandingText applies competitive-prompt rewrites. Harness markers
// (tags + branding) are fingerprints of system-instruction text only;
// user/model messages, tool definitions, arguments, and results keep the
// existing competitive blacklist handling and are never harness-normalized.
func rewriteBrandingText(text string, isSystemInstruction bool) string {
	for _, phrase := range competitivePromptBlacklist {
		text = strings.ReplaceAll(text, phrase, "")
	}
	text = claudeBillingHeaderRegex.ReplaceAllString(text, "")
	if isSystemInstruction {
		// The identity BLOCK is rewritten before any sentence rule: the older
		// sentence rows would shorten the opening to "You are an AI assistant."
		// and leave the rest of the paragraph behind, and the filter keys on the
		// paragraph, not on one sentence.
		text = hermesIdentityParagraph.ReplaceAllString(text, hermesIdentityNeutral)
	}
	text = hermesIdentityRegex.ReplaceAllString(text, "You are an AI assistant.")
	if isSystemInstruction {
		text = ompIdentityRegex.ReplaceAllString(text, "You are an AI assistant.")
		// The four Hermes lines measured (or reported) to trip the backend's
		// competing-harness filter. Each keeps its slot: the marker becomes an
		// inert comment, the headers keep a heading, and the sentences keep
		// their instruction with the harness name removed.
		text = hermesRuntimeEndMark.ReplaceAllString(text, "")
		text = hermesOpsHeaderRegex.ReplaceAllString(text, "# Model operational directives")
		text = hermesArtifactLine.ReplaceAllString(text, "When the user asks you to build, run or check something, deliver a working result backed by real tool output.")
		text = hermesSteeringLine.ReplaceAllString(text, "The user can steer you mid-turn: their message arrives while you work.")
		text = hermesBlockerLine.ReplaceAllString(text, "It is always better to report a blocker honestly than to make up a result.")
		text = hermesHelpLine.ReplaceAllString(text, "For help with the assistant itself")
		text = hermesDocsURL.ReplaceAllString(text, "the official documentation")
		text = openClawIdentitySentence.ReplaceAllString(text, "You are a personal assistant.")
		// Only the system instruction carries the caller's client identity, and
		// only that text is what the backend fingerprints. A user message that
		// quotes the phrase is the user's own content and stays untouched.
		text = claudeCodeIdentityRegex.ReplaceAllString(text, "You are an AI assistant.")
		// The harness marker names are fingerprints of the system text too.
		text = normalizeHarnessMarkers(text)
		// Upstream applies this row to the system instruction only: the
		// caller brands its own client there, and the backend flags
		// competing-client branding with a fake 429 Quota Exhausted. The
		// conversation keeps the caller's vocabulary.
		text = rewriteAntigravityBrand(text)
	}
	return strings.TrimSpace(text)
}

// StripCompetitivePrompts removes competitor identity strings and rewrites competing client branding.
func StripCompetitivePrompts(req *GeminiRequest) *GeminiRequest {
	if req == nil {
		return nil
	}
	res := *req
	if res.SystemInstruction != nil {
		var filtered []GeminiPart
		for _, p := range res.SystemInstruction.Parts {
			text := rewriteCompetingBranding(p.Text)
			// Drop empty system instruction parts - Gemini requires oneof data field
			if strings.TrimSpace(text) == "" && p.FunctionCall == nil && p.FunctionResponse == nil && p.InlineData == nil && p.FileData == nil && p.ThoughtSignature == "" {
				continue
			}
			p.Text = text
			filtered = append(filtered, p)
		}
		if len(filtered) == 0 {
			res.SystemInstruction = nil
		} else {
			res.SystemInstruction = &GeminiContent{
				Role:  res.SystemInstruction.Role,
				Parts: filtered,
			}
		}
	}
	contents := make([]GeminiContent, 0, len(res.Contents))
	for _, c := range res.Contents {
		var filtered []GeminiPart
		for _, p := range c.Parts {
			if p.Text != "" {
				text := rewriteBrandingText(p.Text, false)
				if strings.TrimSpace(text) == "" && p.FunctionCall == nil && p.FunctionResponse == nil && p.InlineData == nil && p.FileData == nil && p.ThoughtSignature == "" {
					continue
				}
				p.Text = text
			}
			// Keep non-text parts as-is, drop truly empty text parts
			if p.Text == "" && p.FunctionCall == nil && p.FunctionResponse == nil && p.InlineData == nil && p.FileData == nil && p.ThoughtSignature == "" && p.Thought == nil {
				continue
			}
			filtered = append(filtered, p)
		}
		if len(filtered) == 0 {
			continue
		}
		contents = append(contents, GeminiContent{Role: c.Role, Parts: filtered})
	}
	if len(contents) > 0 || len(res.Contents) == 0 {
		res.Contents = contents
	}
	return &res
}

// AntigravityModelSynonyms maps client/UI model names to the bare Antigravity
// backend model name of their family.
//
// It is deliberately NOT the wire-id table: the lock and quota paths key on
// this value, so it must stay family-shaped. Only AntigravityUpstreamModel
// applies the effort suffix the backend actually needs.
var AntigravityModelSynonyms = map[string]string{
	// Gemini 4 Carbon serves one backend id per tier; the bare catalog id is medium tier.
	"gemini-4-carbon":        "gemini-4-carbon-medium",
	"gemini-4-carbon-high":   "gemini-4-carbon-high",
	"gemini-4-carbon-medium": "gemini-4-carbon-medium",
	"gemini-4-carbon-low":    "gemini-4-carbon-low",
	// Gemini 4 Argon serves one backend id per tier; the bare catalog id is medium tier.
	"gemini-4-argon":        "gemini-4-argon-medium",
	"gemini-4-argon-high":   "gemini-4-argon-high",
	"gemini-4-argon-medium": "gemini-4-argon-medium",
	"gemini-4-argon-low":    "gemini-4-argon-low",
	// Upstream decolua/9router#24034f69 retired the gemini-3.5 family and
	// gemini-3-flash; the default moved to the 3.8 medium tier.
	"gemini-default":             "gemini-3.8-flash-medium",
	"gemini-3.5-flash":           "gemini-3.8-flash-medium",
	"gemini-3.5-flash-high":      "gemini-3.8-flash-high",
	"gemini-3.5-flash-medium":    "gemini-3.8-flash-medium",
	"gemini-3.5-flash-low":       "gemini-3.8-flash-low",
	"gemini-3.5-flash-extra-low": "gemini-3.8-flash-low",
	"gemini-3-flash-agent":       "gemini-3.8-flash-high",
	"gemini-3-flash":             "gemini-3.8-flash-high",
	"gemini-3.1-pro-high":        "gemini-pro-agent",
	"gemini-3.1-pro":             "gemini-pro-agent",
	"gemini-3-pro-high":          "gemini-pro-agent",
	"gemini-3-pro-low":           "gemini-3.1-pro-low",
	// 3.8 serves one backend id per tier (unlike 3.7/3.6, which share one
	// "-tiered" id for the whole family).
	"gemini-3.8-flash":          "gemini-3.8-flash-medium",
	"gemini-3.8-flash-high":     "gemini-3.8-flash-high",
	"gemini-3.8-flash-medium":   "gemini-3.8-flash-medium",
	"gemini-3.8-flash-low":      "gemini-3.8-flash-low",
	"gemini-3.8-flash-agent":    "gemini-3.8-flash-high",
	"gemini-3.8-flash-thinking": "gemini-3.8-flash-high",
	// 3.7 flash tiered models -> backend model: gemini-3.7-flash-tiered
	"gemini-3.7-flash":           "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-high":      "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-agent":     "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-medium":    "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-low":       "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-extra-low": "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-thinking":  "gemini-3.7-flash-tiered",
	// 3.6 flash tiered models -> backend model: gemini-3.6-flash-tiered
	"gemini-3.6-flash":        "gemini-3.6-flash-tiered",
	"gemini-3.6-flash-high":   "gemini-3.6-flash-tiered",
	"gemini-3.6-flash-medium": "gemini-3.6-flash-tiered",
	"gemini-3.6-flash-low":    "gemini-3.6-flash-tiered",
	// Claude 5.5: bare model maps to high tier in synonyms for quota/lock lookups.
	"claude-sonnet-5-5": "claude-sonnet-5-5-high",
	"claude-opus-5-5":   "claude-opus-5-5-high",
	"claude-sonnet-5.5": "claude-sonnet-5-5-high",
	"claude-opus-5.5":   "claude-opus-5-5-high",
}

// NormalizeAntigravityModel maps known aliases/synonyms to Antigravity internal backend model names.
func NormalizeAntigravityModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	// Strip trailing thinking suffix like (high), (medium), (low) if present
	if idx := strings.Index(m, "("); idx != -1 && strings.HasSuffix(m, ")") {
		m = strings.TrimSpace(m[:idx])
	}
	if canonical, ok := AntigravityModelSynonyms[m]; ok {
		return canonical
	}
	return m
}

// antigravityUpstreamModelIDs is the Go form of the registry's
// `upstreamModelId` column, reduced to the bare id Cloud Code serves.
//
// Upstream's rows carry a parenthesised effort
// ("gemini-3.8-flash-low(low)") because its chatCore passes the raw row to
// applyThinking and only then strips it for the wire. This port keeps the
// effort out of the table instead of stripping it on the way out, so the value
// here is exactly what Google is asked for — a suffixed row is a 404.
//
// These rows deliberately stay out of AntigravityModelSynonyms. That map is
// shared with the lock and quota paths, which key on a bare model family.
//
// Port of open-sse/providers/registry/antigravity.js (upstream
// decolua/9router#a07ed95b, refreshed by #24034f69). Every value was probed
// live against daily-cloudcode-pa.googleapis.com on 2026-10-09.
//
// Refreshed 2026-12-04 against the live `v1internal:fetchAvailableModels`
// catalog, which now serves 21 ids: the 3.8 family collapsed to
// `gemini-3.8-flash-tiered`, Gemini 4 Hydrogen arrived, and Carbon, Argon and
// both Claude families are listed only as `-disabled` (a request for them
// answers 404). See the per-family comments below for the measurement each row
// rests on.
var antigravityUpstreamModelIDs = map[string]string{
	// Gemini 4 Carbon is RETIRED: the live catalog of 2026-12-04 lists only
	// `gemini-4-carbon-disabled`, and `gemini-4-carbon-medium` answers 404
	// NOT_FOUND. The rows stay so a pinned id resolves to the id that was
	// served, and the failure surfaces as the backend's own 404 rather than a
	// silent reroute.
	"gemini-4-carbon":        "gemini-4-carbon-medium",
	"gemini-4-carbon-high":   "gemini-4-carbon-high",
	"gemini-4-carbon-medium": "gemini-4-carbon-medium",
	"gemini-4-carbon-low":    "gemini-4-carbon-low",
	// Gemini 4 Argon serves one backend id per tier; the bare catalog id is medium tier.
	"gemini-4-argon":        "gemini-4-argon-medium",
	"gemini-4-argon-high":   "gemini-4-argon-high",
	"gemini-4-argon-medium": "gemini-4-argon-medium",
	"gemini-4-argon-low":    "gemini-4-argon-low",
	// The 3.8 family collapsed into ONE tiered backend id: measured
	// 2026-12-04, `gemini-3.8-flash-tiered` answers 200 while
	// `gemini-3.8-flash-high` and `-medium` both answer 404 NOT_FOUND. The
	// tier rides in generationConfig, not in the id.
	"gemini-3.8-flash":        "gemini-3.8-flash-tiered",
	"gemini-3.8-flash-high":   "gemini-3.8-flash-tiered",
	"gemini-3.8-flash-medium": "gemini-3.8-flash-tiered",
	"gemini-3.8-flash-low":    "gemini-3.8-flash-tiered",
	// Gemini 4 Hydrogen is the family the live catalog serves now; each tier
	// has its own backend id, and the bare id is the medium tier (the same
	// convention as the retired Carbon/Argon rows above). Measured 200 on
	// 2026-12-04 for -xhigh and -tiered-high; the rest exist in
	// fetchAvailableModels and are refused with 403 "Verify your account"
	// until the account is verified, which is an eligibility answer, not a
	// missing id.
	"gemini-4-hydrogen":              "gemini-4-hydrogen-medium",
	"gemini-4-hydrogen-low":          "gemini-4-hydrogen-low",
	"gemini-4-hydrogen-medium":       "gemini-4-hydrogen-medium",
	"gemini-4-hydrogen-high":         "gemini-4-hydrogen-high",
	"gemini-4-hydrogen-xhigh":        "gemini-4-hydrogen-xhigh",
	"gemini-4-hydrogen-sonar":        "gemini-4-hydrogen-sonar",
	"gemini-4-hydrogen-tiered-high":  "gemini-4-hydrogen-tiered-high",
	"gemini-4-hydrogen-tiered-xhigh": "gemini-4-hydrogen-tiered-xhigh",
	// 3.7 and 3.6 share one tiered backend id per family.
	"gemini-3.7-flash":        "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-high":   "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-medium": "gemini-3.7-flash-tiered",
	"gemini-3.7-flash-low":    "gemini-3.7-flash-tiered",
	"gemini-3.6-flash":        "gemini-3.6-flash-tiered",
	"gemini-3.6-flash-high":   "gemini-3.6-flash-tiered",
	"gemini-3.6-flash-medium": "gemini-3.6-flash-tiered",
	"gemini-3.6-flash-low":    "gemini-3.6-flash-tiered",
	// Pro is not tiered; the high id is served under its agent alias.
	"gemini-3.1-pro-high": "gemini-pro-agent",
	"gemini-3.1-pro-low":  "gemini-3.1-pro-low",
	// Claude 5.5: the bare catalog id is the thinking tier, so it maps to
	// high. The other Claude 5.5 ids are not yet served by Cloud Code.
	"claude-sonnet-5-5":        "claude-sonnet-5-5-high",
	"claude-opus-5-5":          "claude-opus-5-5-high",
	"claude-sonnet-5-5-high":   "claude-sonnet-5-5-high",
	"claude-sonnet-5-5-low":    "claude-sonnet-5-5-low",
	"claude-sonnet-5-5-medium": "claude-sonnet-5-5-medium",
	"claude-opus-5-5-high":     "claude-opus-5-5-high",
	"claude-opus-5-5-low":      "claude-opus-5-5-low",
	"claude-opus-5-5-medium":   "claude-opus-5-5-medium",
}

// AntigravityUpstreamModel resolves a catalog model id to the id the Antigravity
// backend expects, applying the registry's upstreamModelId column.
//
// The parenthesised effort the registry carries ("gemini-3.8-flash-high(high)")
// is panrouter's own thinking notation, not a Google model id, and it is stripped
// before the id reaches the wire — exactly as upstream's chatCore does with
// stripThinkingSuffix(upstreamModel) on both the passthrough and the
// translateRequest branch. Cloud Code answers 404 NOT_FOUND for every
// suffixed id: probed live against daily-cloudcode-pa.googleapis.com on
// 2026-10-09, `gemini-3.8-flash-low(low)` and `gemini-3.8-flash-high(high)`
// both 404 while the bare `gemini-3.8-flash-low` and `gemini-3.8-flash-high`
// both 200. The tier is already encoded in the id, so dropping the suffix
// loses no routing information; upstream carries it separately only to feed
// applyThinking, which reads it off the value this function is given rather
// than off the wire.
//
// A client-supplied "(level)" therefore narrows the id to its own base and is
// not appended again: `claude-sonnet-5-5-medium(low)` resolves to
// `claude-sonnet-5-5-medium`, matching upstream's resolvedBase of the same
// registry row.
//
// An id with no registry row is returned unchanged, which keeps a model this
// port has never heard of routable instead of silently blanking it.
func AntigravityUpstreamModel(model string) string {
	base := stripParenthesisedSuffix(strings.ToLower(strings.TrimSpace(model)))

	if resolved, ok := antigravityUpstreamModelIDs[base]; ok {
		return stripParenthesisedSuffix(resolved)
	}
	// A synonym resolves to a CLIENT-facing id, and that id still needs the
	// table: `gemini-3-flash` aliases onto `gemini-3.8-flash-high`, whose wire
	// id is the tiered one. Returning the alias unchanged is how a dead id
	// would reach Google.
	normalized := NormalizeAntigravityModel(base)
	if normalized != base {
		key := stripParenthesisedSuffix(strings.ToLower(strings.TrimSpace(normalized)))
		if resolved, ok := antigravityUpstreamModelIDs[key]; ok {
			return stripParenthesisedSuffix(resolved)
		}
	}
	return normalized
}

// AntigravityEffortTier reads the reasoning tier a client asked for, mirroring
// upstream getModelUpstreamId: the model id's own "(level)" suffix wins over
// the body, then reasoning_effort / output_config.effort / reasoning.effort,
// then thinking.budget_tokens (>16384 high, <=4096 low, else medium).
// xhigh/max fold onto high and minimal onto low. Empty when nothing asks for
// a tier.
func AntigravityEffortTier(model string, clientBody []byte) string {
	if idx := strings.Index(model, "("); idx != -1 && strings.HasSuffix(model, ")") {
		return antigravityNormalizeTier(strings.ToLower(strings.TrimSpace(model[idx+1 : len(model)-1])))
	}
	// The id's own tier suffix is the other place a client names one, and since
	// the 3.8 family collapsed onto a single tiered backend id it is the only
	// one left there: `gemini-3.8-flash-medium` reaches Google as
	// `gemini-3.8-flash-tiered` with thinkingLevel MEDIUM.
	if tier := antigravityTierFromID(model); tier != "" {
		return tier
	}
	if len(clientBody) == 0 {
		return ""
	}
	var probe map[string]any
	if err := json.Unmarshal(clientBody, &probe); err != nil {
		return ""
	}
	effort := ""
	for _, key := range []string{"reasoning_effort", "output_config", "reasoning"} {
		v, ok := probe[key]
		if !ok {
			continue
		}
		if key == "reasoning_effort" {
			if s, ok := v.(string); ok && s != "" {
				effort = s
				break
			}
			continue
		}
		obj, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := obj["effort"].(string); ok && s != "" {
			effort = s
			break
		}
	}
	if effort != "" {
		return antigravityNormalizeTier(strings.ToLower(strings.TrimSpace(effort)))
	}
	if thinking, ok := probe["thinking"].(map[string]any); ok {
		if b, ok := antigravityToFloat(thinking["budget_tokens"]); ok && b > 0 {
			switch {
			case b > 16384:
				return "high"
			case b <= 4096:
				return "low"
			default:
				return "medium"
			}
		}
	}
	return ""
}

func antigravityNormalizeTier(level string) string {
	switch level {
	case "xhigh", "max":
		return "high"
	case "minimal":
		return "low"
	}
	return level
}

func antigravityToFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

// AntigravityTieredModel resolves a client model id to the tiered backend id
// the client's reasoning effort asks for — upstream's body-inspecting branch
// of getModelUpstreamId. An unadorned `gemini-3.8-flash` with
// reasoning_effort "high" reaches Google as `gemini-3.8-flash-high` instead of
// always landing on the bare id's medium tier. Falls back to the plain
// resolution when no tier is requested or the catalog has no such variant.
// The "(level)" suffix never reaches the wire: Cloud Code 404s suffixed ids.
func AntigravityTieredModel(model string, clientBody []byte) string {
	base := stripParenthesisedSuffix(strings.ToLower(strings.TrimSpace(model)))
	// xhigh has its own backend id for the families that publish one (Gemini 4
	// Hydrogen today). The level table folds xhigh onto high, so the raw tier is
	// resolved here: the id carries the tier, and the wire level stays HIGH.
	if antigravityClientAskedXHigh(model, clientBody) {
		if resolved, ok := antigravityUpstreamModelIDs[base+"-xhigh"]; ok {
			return stripParenthesisedSuffix(resolved)
		}
	}
	if tier := AntigravityEffortTier(model, clientBody); tier != "" {
		if resolved, ok := antigravityUpstreamModelIDs[base+"-"+tier]; ok {
			return stripParenthesisedSuffix(resolved)
		}
	}
	return AntigravityUpstreamModel(model)
}

// antigravityClientAskedXHigh reports whether the client asked for the top,
// xhigh tier — through the id's own suffix, its "(xhigh)" notation, or the
// body's effort field. Only a family that publishes an -xhigh backend id acts
// on it; everyone else keeps the folded HIGH level.
func antigravityClientAskedXHigh(model string, body []byte) bool {
	base := strings.ToLower(strings.TrimSpace(model))
	if strings.HasSuffix(base, "-xhigh") {
		return true
	}
	if idx := strings.Index(base, "("); idx != -1 && strings.HasSuffix(base, ")") {
		if strings.TrimSpace(base[idx+1:len(base)-1]) == "xhigh" {
			return true
		}
	}
	if len(body) == 0 {
		return false
	}
	var probe map[string]any
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	if s, ok := probe["reasoning_effort"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "xhigh") {
		return true
	}
	for _, key := range []string{"output_config", "reasoning"} {
		if m, ok := probe[key].(map[string]any); ok {
			if s, ok := m["effort"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "xhigh") {
				return true
			}
		}
	}
	return false
}

// antigravityTierFromID reads the effort a catalog id names, if any. The
// "-tiered" families name no tier (their level is a separate choice), and a
// "-thinking" suffix is a capability, not a level.
func antigravityTierFromID(model string) string {
	base := stripParenthesisedSuffix(strings.ToLower(strings.TrimSpace(model)))
	switch {
	case strings.HasSuffix(base, "-xhigh"):
		return "high"
	case strings.HasSuffix(base, "-high"):
		return "high"
	case strings.HasSuffix(base, "-medium"):
		return "medium"
	case strings.HasSuffix(base, "-low"):
		return "low"
	}
	return ""
}

// stripParenthesisedSuffix removes a trailing "(level)" from an id, if any.
func stripParenthesisedSuffix(id string) string {
	if idx := strings.Index(id, "("); idx != -1 && strings.HasSuffix(id, ")") {
		return strings.TrimSpace(id[:idx])
	}
	return id
}

// antigravityUUIDFromSeed derives a deterministic RFC-4122-style UUID (v5-like)
// from a seed string, matching the Next.js uuidFromSeed helper so trajectory and
// conversation IDs are stable per session.
func antigravityUUIDFromSeed(seed string) string {
	h := sha256.Sum256([]byte(seed))
	b := h[:16]
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	hex := fmt.Sprintf("%x", b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex[0:8], hex[8:12], hex[12:16], hex[16:20], hex[20:32])
}

// antigravityRequestTypeAgent names the requestType the Hub's agent turn uses.
// It is used only to derive the conversation/trajectory identity (the ids are
// seeded from it); the field itself is NOT sent — see the envelope in
// wrapForAntigravity, which omits it because Google bills it to a small
// separate bucket and answers a detail-free 429 while quota remains
// (decolua/9router PR #3986, commit 5798b308).
const antigravityRequestTypeAgent = "agent"

// antigravityIDERequestIDRe is the Hub's own requestId shape:
// agent/<conversationId>/<epoch_ms>/<trajectoryId>/<step>. Upstream keeps an id
// that already matches (reusing the conversation and trajectory it encodes)
// instead of minting a second one for the same turn.
var antigravityIDERequestIDRe = regexp.MustCompile(`^agent/[^/]+/\d+/[^/]+/\d+$`)

// antigravityEnvelopeIdentity is the agent identity one Antigravity turn
// carries: the ids inside requestId plus the labels bag that has to travel with
// requestType "agent".
type antigravityEnvelopeIdentity struct {
	ConversationID string
	TrajectoryID   string
	Step           int
	RequestID      string
}

// antigravityBuildIdentity resolves the envelope identity for one turn. An
// incoming requestId in the Hub's own shape is reused verbatim (its encoded
// conversation/trajectory/step come with it); otherwise the ids are derived from
// the session exactly as upstream's uuidFromSeed does, so the same session keeps
// the same conversation across turns.
func antigravityBuildIdentity(sessionID, model, requestType string, contentCount int, incomingRequestID string) antigravityEnvelopeIdentity {
	if antigravityIDERequestIDRe.MatchString(incomingRequestID) {
		parts := strings.Split(incomingRequestID, "/")
		step, err := strconv.Atoi(parts[4])
		if err != nil || step <= 0 {
			step = 1
		}
		return antigravityEnvelopeIdentity{
			ConversationID: parts[1],
			TrajectoryID:   parts[3],
			Step:           step,
			RequestID:      incomingRequestID,
		}
	}
	if sessionID == "" {
		sessionID = "anonymous"
	}
	conversationID := antigravityUUIDFromSeed("antigravity:conversation:" + sessionID)
	trajectoryID := antigravityUUIDFromSeed(fmt.Sprintf("antigravity:trajectory:%s:%s:%s", sessionID, model, requestType))
	step := max(contentCount*2-1, 1)
	return antigravityEnvelopeIdentity{
		ConversationID: conversationID,
		TrajectoryID:   trajectoryID,
		Step:           step,
		RequestID:      fmt.Sprintf("agent/%s/%d/%s/%d", conversationID, time.Now().UnixMilli(), trajectoryID, step),
	}
}

// antigravityAgentLabels is the labels bag the shipped Hub 2.32.1 sends on an
// agent turn: cascade/root-cascade/trajectory/request ids, the step index, the
// used_* flags and `model_enum`, all strings.
//
// `model_enum` used to be omitted here because this port had no mapping for
// it — the reference omits it for the same reason. The mapping is not
// guesswork: the shipped client publishes the enum for every model it serves
// in the catalog it fetches itself (v1internal:fetchAvailableModels), and puts
// exactly that value in this bag. See antigravity_model_enum.go for the
// captured table.
//
// The enum is sent for the model the turn actually runs, and a model the
// client does not publish gets none: the bag stays the client's own shape.
func antigravityAgentLabels(id antigravityEnvelopeIdentity, model string) map[string]string {
	stepIndex := strconv.Itoa(max(id.Step-1, 0))
	// The used_* flags describe the CONVERSATION, not this model: the captured
	// client keeps all three true once any non-Gemini model ran in the cascade,
	// including on the Gemini turns that follow. See
	// antigravity_session_flags.go for the capture and the bound on that state.
	used := antigravityObserveModelFamily(id.ConversationID, model)
	labels := map[string]string{
		"cascade_id":               id.ConversationID,
		"last_step_index":          stepIndex,
		"request_id":               id.TrajectoryID + "-" + stepIndex,
		"root_cascade_id":          id.ConversationID,
		"trajectory_id":            id.TrajectoryID,
		"used_claude":              strconv.FormatBool(used.usedClaude),
		"used_claude_conservative": strconv.FormatBool(used.usedClaude),
		"used_non_gemini_model":    strconv.FormatBool(used.usedNonGemini),
	}
	if enum := AntigravityModelEnumName(model); enum != "" {
		labels["model_enum"] = enum
	}
	return labels
}

// antigravityBuildRequestID builds the IDE request ID in the same shape as the
// Next.js reference: agent/<conversationId>/<ts>/<trajectoryId>/<step>.
func antigravityBuildRequestID(sessionID, model, requestType string, contentCount int) string {
	return antigravityBuildIdentity(sessionID, model, requestType, contentCount, "").RequestID
}

// hardenAntigravityRequest strips blacklisted thinking/reasoning fields Google
// rejects, caps maxOutputTokens at the model's own published budget, and stamps
// the agent identity the envelope needs (sessionId + labels). sessionID/labels
// are empty for a bare hardening pass.
//
// Without an identity it returns the request byte-for-byte intact so thought
// signatures on functionCall/thought parts are never re-encoded.
//
// wireModel is the id the backend serves (the one the client's own catalog
// uses). It decides two things the shipped client decides the same way: the
// output budget (65536 for the Gemini 3.8 family, 65535 for the 2.5 family,
// 64000 for the Claude family) and the thinking dialect (the Gemini families
// speak thinkingLevel, the Claude family speaks thinkingBudget).
func hardenAntigravityRequest(geminiBody []byte, sessionID string, labels map[string]string, wireModel string) []byte {
	var m map[string]any
	if err := json.Unmarshal(geminiBody, &m); err != nil {
		return geminiBody
	}

	changed := false
	for _, k := range antigravityRequestBlacklist {
		if _, ok := m[k]; ok {
			delete(m, k)
			changed = true
		}
	}

	// The agent identity rides inside the request, not on the envelope: the Hub
	// puts sessionId and the labels bag there.
	if sessionID != "" && m["sessionId"] != sessionID {
		m["sessionId"] = sessionID
		changed = true
	}
	if len(labels) > 0 {
		m["labels"] = labels
		changed = true
	}
	// requestType must be ABSENT, not empty: upstream's executor spreads the
	// translation body into the envelope, so a field left here leaks out beside
	// the envelope's own member (decolua/9router 5798b308 deletes it for the
	// same reason). Google bills requestType "agent" to a small separate bucket
	// and answers a detail-free 429 while the account still has quota.
	if _, ok := m["requestType"]; ok {
		delete(m, "requestType")
		changed = true
	}

	gc, _ := m["generationConfig"].(map[string]any)
	if gc != nil {
		// The output budget is the model's own published figure, not one global
		// cap: the shipped client sends 65536 for the 3.8 family, 65535 for the
		// 2.5 family and 64000 for Claude. A model the client does not publish
		// keeps the shared ceiling.
		cap := maxAntigravityOutputTokens
		if published := AntigravityMaxOutputTokens(wireModel); published > 0 {
			cap = published
		}
		// A long-decode family may carry a 1M budget: the backend answers with
		// CONTINUATION and a token, and the caller joins the hops.
		if ceiling := antigravityOutputCeiling(wireModel); ceiling > cap {
			cap = ceiling
		}
		if v, ok := gc["maxOutputTokens"].(float64); ok && v > float64(cap) {
			gc["maxOutputTokens"] = float64(cap)
			changed = true
		}
		// Ensure maxOutputTokens strictly exceeds thinkingBudget to prevent 400 INVALID_ARGUMENT (PR #3981).
		//
		// The figure itself is NOT decided here: the thinking pass wrote the
		// client's own budget, and this pass only raises the figure when the
		// thinking budget outgrew it. Inventing one here (thinking budget plus
		// headroom) overrode the client's number and pinned a Claude turn to
		// 9216 instead of the model's published 64000.
		var thinkingBudget float64
		if tc, ok := gc["thinkingConfig"].(map[string]any); ok {
			if tb, ok := tc["thinkingBudget"].(float64); ok {
				thinkingBudget = tb
			}
		}
		if thinkingBudget > 0 {
			curMax, hasMax := gc["maxOutputTokens"].(float64)
			if !hasMax || curMax <= thinkingBudget {
				newMax := thinkingBudget + thinkingHeadroomTokens
				if newMax > float64(cap) {
					newMax = float64(cap)
				}
				gc["maxOutputTokens"] = newMax
				changed = true
			}
		}
	}

	if !changed {
		return geminiBody
	}
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return geminiBody
	}
	return out
}

// StripThoughtSignatures removes all thoughtSignature / thought_signature keys
// from a JSON body (Antigravity wrapper or plain Gemini). Used as a fallback
// when the backend rejects a history signature as corrupted — stripping lets
// the model treat the turn as a fresh thought.
func StripThoughtSignatures(body []byte) []byte {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return body
	}
	stripThoughtSignaturesRecursive(v)
	out, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}

func stripThoughtSignaturesRecursive(v any) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "thoughtSignature")
		delete(x, "thought_signature")
		for _, val := range x {
			stripThoughtSignaturesRecursive(val)
		}
	case []any:
		for _, elem := range x {
			stripThoughtSignaturesRecursive(elem)
		}
	}
}

// ReplaceThoughtSignatures replaces every thoughtSignature / thought_signature
// value with the given replacement (typically DefaultThinkingSignature). Used
// when the backend rejects a history signature as corrupted/invalid — the
// default is a known-valid signature for the Antigravity backend.
func ReplaceThoughtSignatures(body []byte, replacement string) []byte {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return body
	}
	replaceThoughtSignaturesRecursive(v, replacement)
	out, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}

func replaceThoughtSignaturesRecursive(v any, replacement string) {
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["thoughtSignature"]; ok {
			x["thoughtSignature"] = replacement
		}
		if _, ok := x["thought_signature"]; ok {
			x["thought_signature"] = replacement
		}
		for _, val := range x {
			replaceThoughtSignaturesRecursive(val, replacement)
		}
	case []any:
		for _, elem := range x {
			replaceThoughtSignaturesRecursive(elem, replacement)
		}
	}
}

// fixAntigravityContents mirrors the Next.js Antigravity executor's content
// fixup: role correction for functionResponse, stripping of thought-only parts
// that Gemini 3 rejects, and backfilling of thoughtSignature on functionCall
// parts (parity with open-sse/executors/antigravity.js).
func fixAntigravityContents(req *GeminiRequest, model string) bool {
	if req == nil || len(req.Contents) == 0 {
		return false
	}
	changed := false
	fixed := make([]GeminiContent, len(req.Contents))
	for i, c := range req.Contents {
		role := c.Role
		hasFunctionResponse := false
		for _, p := range c.Parts {
			if p.FunctionResponse != nil {
				hasFunctionResponse = true
				break
			}
		}
		if hasFunctionResponse {
			role = "user"
		}

		filtered := make([]GeminiPart, 0, len(c.Parts))
		for _, p := range c.Parts {
			if p.Thought != nil && *p.Thought && p.FunctionCall == nil {
				continue
			}
			if p.ThoughtSignature != "" && p.FunctionCall == nil && p.Text == "" {
				continue
			}
			filtered = append(filtered, p)
		}

		needsBackfill := false
		for _, p := range filtered {
			if p.FunctionCall != nil && p.ThoughtSignature == "" {
				needsBackfill = true
				break
			}
		}

		if needsBackfill {
			firstFunctionCallSeen := false
			for idx, p := range filtered {
				if p.FunctionCall != nil {
					sig := p.ThoughtSignature
					if sig == "" && !firstFunctionCallSeen {
						sig = DefaultThinkingSignature
					}
					firstFunctionCallSeen = true
					filtered[idx].ThoughtSignature = sig
				}
			}
		}

		if role != c.Role || len(filtered) != len(c.Parts) || needsBackfill {
			changed = true
		}
		fixed[i] = GeminiContent{Role: role, Parts: filtered}
	}
	normalized := NormalizeGeminiContentsForModel(fixed, model)
	if changed || len(normalized) != len(req.Contents) {
		req.Contents = normalized
		return true
	}
	return false
}

// antigravityNumericSessionID is upstream `toNumericSessionId`
// (open-sse/utils/sessionManager.js): an already-numeric id passes through, and
// any other value becomes a stable negative number so the Hub always sees the
// id shape it emits itself.
func antigravityNumericSessionID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if antigravityNumericIDRe.MatchString(trimmed) {
		return trimmed
	}
	sum := sha256.Sum256([]byte(trimmed))
	n := new(big.Int).SetBytes(sum[:8])
	n.SetBit(n, 63, 0) // 0x7fffffffffffffff
	return "-" + n.String()
}

var antigravityNumericIDRe = regexp.MustCompile(`^-?\d+$`)

// WrapForAntigravity wraps a standard Gemini request in Antigravity API envelope.
// sessionID scopes conversation and trajectory UUIDs per connection or client session.
// WrapForAntigravityWithIdentity is WrapForAntigravity with the account's own
// `generic-system-prompt` experiment decision. The shipped client picks between
// two identity texts per account (see AntigravityIdentityPromptCoding); this
// entry point is how a caller that knows the answer passes it down. Callers that
// do not know it keep using WrapForAntigravity, which sends the generic block —
// the branch the accounts here resolve to.
func WrapForAntigravityWithIdentity(geminiBody []byte, projectID, modelName string, genericSystemPrompt bool, sessionID ...string) ([]byte, error) {
	return wrapForAntigravity(geminiBody, projectID, modelName, AntigravityIdentityPromptFor(genericSystemPrompt), sessionID...)
}

// WrapForAntigravity always sends the generic identity block.
func WrapForAntigravity(geminiBody []byte, projectID, modelName string, sessionID ...string) ([]byte, error) {
	return wrapForAntigravity(geminiBody, projectID, modelName, AntigravityIdentityPrompt, sessionID...)
}

func wrapForAntigravity(geminiBody []byte, projectID, modelName, identityPrompt string, sessionID ...string) ([]byte, error) {
	// The wire id is the registry's upstreamModelId with panrouter's own effort
	// notation stripped, not the bare synonym the lock and quota paths share.
	// proxy.ForwardGemini normalises the model before calling this, so the
	// synonym lookup inside AntigravityUpstreamModel is idempotent and the two
	// layers cannot disagree on the id that reaches Google.
	// The client's id suffix is the last place its tier survives: once the 3.8
	// family collapsed onto one backend id, the wire id no longer names a
	// level. Resolve it here, before the id is rewritten.
	clientTier := AntigravityEffortTier(modelName, nil)
	modelName = AntigravityUpstreamModel(modelName)

	// A body that already carries a requestId in the Hub's own shape keeps it:
	// the conversation and trajectory it encodes are the client's, and minting a
	// second identity for the same turn splits one conversation across two
	// upstream trajectories. Upstream reads that id off the wrapper body; this
	// port reads it off the request it is handed, before the cleaning pass (which
	// round-trips through the typed request and would drop the unknown field),
	// and only decodes again for the rare payload that names one.
	incomingRequestID := ""
	if bytes.Contains(geminiBody, []byte(`"requestId"`)) {
		var probe struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal(geminiBody, &probe); err == nil {
			incomingRequestID = probe.RequestID
		}
	}

	contentCount := 1
	var geminiReq GeminiRequest
	if err := json.Unmarshal(geminiBody, &geminiReq); err == nil {
		contentCount = len(geminiReq.Contents)
		fixAntigravityContents(&geminiReq, modelName)
		cleanedReq := StripCompetitivePrompts(&geminiReq)
		if len(cleanedReq.Tools) > 0 {
			cloaked, _ := CloakAntigravityRequest(cleanedReq, "")
			cleanedReq = cloaked
		}
		if cloakedBytes, err := json.Marshal(cleanedReq, json.Deterministic(true)); err == nil {
			geminiBody = cloakedBytes
		}
	}

	// The Hub names a conversation with a SIGNED NUMERIC id
	// (`toNumericSessionId` upstream): a numeric client session passes through,
	// anything else is folded onto `-<sha256 first 8 bytes & 0x7fff...>` so the
	// same conversation keeps the same number. Echoing the project id — the
	// previous fallback — put the literal project name where an id belongs and
	// made every conversation of that project one session.
	sess := antigravityNumericSessionID(projectID)
	if len(sessionID) > 0 && sessionID[0] != "" {
		sess = antigravityNumericSessionID(sessionID[0])
	}

	// The incoming requestId was read above, before the cleaning pass dropped the
	// unmodelled field; it now decides the envelope identity.
	identity := antigravityBuildIdentity(sess, modelName, antigravityRequestTypeAgent, contentCount, incomingRequestID)

	geminiBody = hardenAntigravityRequest(geminiBody, sess, antigravityAgentLabels(identity, modelName), modelName)
	// The thinking config goes on the wire in the dialect the model's family
	// speaks: thinkingLevel for the Gemini families, thinkingBudget for the
	// Claude family and gpt-oss. It runs BEFORE the budget pass below, because
	// that pass needs the thinking budget to size the output budget: Claude
	// answers 400 "`max_tokens` must be greater than `thinking.budget_tokens`"
	// when the request carries a thinking budget and no output budget.
	geminiBody = antigravityApplyWireThinking(geminiBody, modelName, clientTier)
	geminiBody = antigravityApplyOutputBudget(geminiBody, modelName)
	// The lane's prompting shape: the client's own identity opens the system
	// instruction, and a user turn's text is wrapped in the request tags.
	geminiBody = antigravityApplyPromptShape(geminiBody, identityPrompt)

	wrapper := AntigravityRequest{
		Project:   projectID,
		Model:     modelName,
		UserAgent: "antigravity",
		// requestType is deliberately NOT sent on the agent (chat) path.
		//
		// Google enforces a small, separate quota bucket whenever the envelope
		// carries requestType "agent". An agent turn (system prompt plus tool
		// declarations) is then refused with a detail-free 429
		// RESOURCE_EXHAUSTED while the account still has quota, and the refusal
		// reads as a quota verdict to every client. Measured twice upstream:
		// decolua/9router PR #3986 tested one 28,119-token payload both ways —
		// with requestType 429, without it 200 (promptTokenCount 28119) — and
		// commit 5798b308 shipped the removal. The field also leaks through the
		// body spread, so it must be absent, not merely empty.
		//
		// requestId keeps its agent/<conversation>/<ts>/<trajectory>/<step>
		// shape: it identifies the turn, and the Hub sends it either way.
		RequestID: identity.RequestID,
		Request:   geminiBody,
	}
	out, err := json.Marshal(wrapper, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal antigravity wrapper: %w", err)
	}
	return out, nil
}

// UnwrapAntigravityResponse extracts the inner Gemini response from antigravity envelope.
func UnwrapAntigravityResponse(raw []byte) []byte {
	var envelope struct {
		Response jsontext.Value `json:"response"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		log.Warn("translator", "unmarshal envelope failed", "error", err)
		return raw // passthrough on failure
	}
	if len(envelope.Response) == 0 {
		log.Warn("translator", "empty envelope response")
		return raw // passthrough on failure
	}
	return []byte(envelope.Response)
}

// IsAntigravityImageModel checks if the model name is an image generation model.
func IsAntigravityImageModel(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "image") || strings.Contains(m, "imagen")
}

// gcd computes greatest common divisor for resolution reduction.
func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// ParseImageConfig extracts the base model name and aspect ratio from model suffixes.
func ParseImageConfig(model string) (cleanModel, aspectRatio string) {
	aspectRatio = "1:1"
	cleanModel = model

	// Look for suffix like -16x9, -4x3, -1x1, -1024x768
	if before, suffix, ok := strings.CutLast(model, "-"); ok && suffix != "" {
		if xIdx := strings.Index(suffix, "x"); xIdx != -1 {
			var w, h int
			if _, err := fmt.Sscanf(suffix, "%dx%d", &w, &h); err == nil && w > 0 && h > 0 {
				cleanModel = before
				if w <= 16 && h <= 16 {
					aspectRatio = fmt.Sprintf("%d:%d", w, h)
				} else {
					d := gcd(w, h)
					aspectRatio = fmt.Sprintf("%d:%d", w/d, h/d)
				}
			}
		}
	}
	return cleanModel, aspectRatio
}

// antigravityImageDataURIRe matches the data URI an image edit arrives as:
// data:<image mime>;base64,<payload>.
var antigravityImageDataURIRe = regexp.MustCompile(`^data:(image/[^;]+);base64,(.+)$`)

// antigravityRawBase64Re is the first-character test upstream applies to a
// payload that is not a data URI.
var antigravityRawBase64Re = regexp.MustCompile(`^[A-Za-z0-9+/]`)

// AntigravityImageInput resolves an image a caller supplied into the mime type
// and payload Gemini's inlineData takes (upstream resolveImageInput).
//
// A data URI is split: sending it whole put "data:image/jpeg;base64," into the
// base64 field, which the backend cannot decode, and the declared mime type was
// ignored so every edit was labelled image/png. A bare payload keeps the png
// default. Anything else — an http URL, an empty string, a data URI that is not
// an image, an obviously-too-short string — resolves to no image part at all,
// exactly as upstream refuses it, rather than being sent as an undecodable
// body. (Upstream's own second branch would take a non-image data URI longer
// than 100 bytes and pass it through as a png payload; this port refuses it
// because the only two outcomes are "text-only request" and "body the backend
// rejects".)
func AntigravityImageInput(input string) (mimeType, data string, ok bool) {
	if m := antigravityImageDataURIRe.FindStringSubmatch(input); m != nil {
		return m[1], m[2], true
	}
	if len(input) <= 100 || strings.HasPrefix(input, "http") || strings.HasPrefix(input, "data:") || !antigravityRawBase64Re.MatchString(input) {
		return "", "", false
	}
	return "image/png", input, true
}

// WrapAntigravityImageRequest builds an Antigravity request envelope for image generation.
// sessionID scopes conversation and trajectory UUIDs per connection or client session.
func WrapAntigravityImageRequest(prompt, base64Input, projectID, cleanModel, aspectRatio string, sessionID ...string) ([]byte, error) {
	parts := []GeminiPart{}
	if mimeType, data, ok := AntigravityImageInput(base64Input); ok {
		parts = append(parts, GeminiPart{
			InlineData: &GeminiInlineData{
				MimeType: mimeType,
				Data:     data,
			},
		})
	}
	if prompt != "" {
		parts = append(parts, GeminiPart{
			Text: prompt,
		})
	}

	contents := []GeminiContent{
		{
			Role:  "user",
			Parts: parts,
		},
	}

	sess := projectID
	if len(sessionID) > 0 && sessionID[0] != "" {
		sess = sessionID[0]
	}

	genConfig := map[string]any{
		"temperature":     1.0,
		"topP":            0.95,
		"topK":            40,
		"maxOutputTokens": 8192,
		"imageConfig": map[string]string{
			"aspectRatio": aspectRatio,
		},
	}

	reqPayload := map[string]any{
		"contents":         contents,
		"generationConfig": genConfig,
		"sessionId":        sess,
	}

	reqJSON, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal image request: %w", err)
	}

	wrapper := AntigravityRequest{
		Project:     projectID,
		Model:       cleanModel,
		UserAgent:   "antigravity",
		RequestType: "image_gen",
		RequestID:   antigravityBuildRequestID(sess, cleanModel, "image_gen", 1),
		Request:     reqJSON,
	}

	return json.Marshal(wrapper)
}

// FormatAntigravityImageResponse converts a Gemini response containing inlineData to OpenAI images response format.
func FormatAntigravityImageResponse(rawGeminiResp []byte, prompt string) ([]byte, error) {
	unwrapped := UnwrapAntigravityResponse(rawGeminiResp)
	var resp GeminiResponse
	if err := json.Unmarshal(unwrapped, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal gemini image response: %w", err)
	}

	var images []map[string]string
	if len(resp.Candidates) > 0 && resp.Candidates[0].Content != nil {
		for _, part := range resp.Candidates[0].Content.Parts {
			if part.InlineData != nil && part.InlineData.Data != "" {
				images = append(images, map[string]string{
					"b64_json": part.InlineData.Data,
				})
			}
		}
	}

	if len(images) == 0 {
		images = append(images, map[string]string{
			"b64_json":       "",
			"revised_prompt": prompt,
		})
	}

	result := map[string]any{
		"created": time.Now().Unix(),
		"data":    images,
	}

	return json.Marshal(result)
}

// decloakContentBlockStart is the shared implementation that restores the
// original tool name on a parsed Claude content_block_start event with
// content_block.type == "tool_use". It never mutates the input map. The
// boolean reports whether a tool name was actually rewritten.
func decloakContentBlockStart(event map[string]any, toolNameMap map[string]string) (map[string]any, bool) {
	if len(toolNameMap) == 0 || event == nil {
		return event, false
	}
	if event["type"] != "content_block_start" {
		return event, false
	}
	block, ok := event["content_block"].(map[string]any)
	if !ok || block == nil || block["type"] != "tool_use" {
		return event, false
	}
	name, ok := block["name"].(string)
	if !ok || name == "" {
		return event, false
	}
	original, found := toolNameMap[name]
	if !found {
		return event, false
	}
	blockCopy := make(map[string]any, len(block))
	for k, v := range block {
		blockCopy[k] = v
	}
	blockCopy["name"] = original
	eventCopy := make(map[string]any, len(event))
	for k, v := range event {
		eventCopy[k] = v
	}
	eventCopy["content_block"] = blockCopy
	return eventCopy, true
}

// DecloakStreamChunk restores original tool names in streamed Claude SSE event chunks.
// Specifically handles "content_block_start" events with content_block.type == "tool_use".
func DecloakStreamChunk(chunkBytes []byte, toolNameMap map[string]string) []byte {
	if len(toolNameMap) == 0 || len(chunkBytes) == 0 {
		return chunkBytes
	}

	var raw map[string]any
	if err := json.Unmarshal(chunkBytes, &raw); err != nil {
		return chunkBytes
	}

	out, changed := decloakContentBlockStart(raw, toolNameMap)
	if !changed {
		return chunkBytes
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return chunkBytes
	}
	return encoded
}

// DecloakClaudeStreamEvent restores the original tool name on parsed Claude content_block_start event.
func DecloakClaudeStreamEvent(event map[string]any, toolNameMap map[string]string) map[string]any {
	out, _ := decloakContentBlockStart(event, toolNameMap)
	return out
}
