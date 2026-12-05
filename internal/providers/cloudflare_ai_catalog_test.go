package providers

import "testing"

// TestCloudflareAICatalogKeepsRetiredModelsOut pins the prune: Cloudflare answers
// 410 for a retired Workers AI id, so a row that still declares one is a model the
// picker offers and the provider always refuses (decolua/9router ecb4d49e, #5735 —
// 24 models were retired on 2026-11-20). The replacements that same commit lists
// have to be reachable, or the family loses its models one prune at a time.
func TestCloudflareAICatalogKeepsRetiredModelsOut(t *testing.T) {
	retired := []string{
		"@cf/meta/llama-3.2-1b-instruct",
		"@cf/meta/llama-3.2-3b-instruct",
		"@cf/meta/llama-3.1-8b-instruct-fp8",
		"@cf/qwen/qwq-32b",
		"@cf/deepseek-ai/deepseek-r1-distill-qwen-32b",
		"@cf/moonshotai/kimi-k2.6",
		"@cf/bytedance/stable-diffusion-xl-lightning",
		"@cf/lykon/dreamshaper-8-lcm",
		"@cf/runwayml/stable-diffusion-v1-5-inpainting",
		"@cf/stabilityai/stable-diffusion-xl-base-1.0",
		// Absent from the live catalog even though they were never "retired".
		"@cf/meta/llama-3.1-8b-instruct-fp8-fast",
		"@cf/meta/llama-3.1-70b-instruct-fp8-fast",
		"@cf/runwayml/stable-diffusion-v1-5-img2img",
	}
	replacements := []string{
		"@cf/meta/llama-4-scout-17b-16e-instruct",
		"@cf/deepseek-ai/deepseek-v4.1-flash-1017",
		"@cf/google/gemma-4-26b-a4b-it",
		"@cf/zai-org/glm-5.3",
		"@cf/openai/gpt-oss-120b",
		"@cf/openai/gpt-oss-20b",
		"@cf/qwen/qwen3.8-27b",
	}

	declared := map[string]bool{}
	for _, id := range GetProviderModels("cloudflare-ai") {
		declared[id] = true
	}
	for _, id := range retired {
		if declared[id] {
			t.Errorf("%s is retired or absent upstream and must not be declared", id)
		}
	}
	for _, id := range replacements {
		if !declared[id] {
			t.Errorf("%s is a replacement from the same upstream commit and must be declared", id)
		}
	}
}

// TestCloudflareAIFreeModelsAreDeclared guards the other half: a free-tier entry
// that names a model the provider no longer declares offers a model that cannot
// be served.
func TestCloudflareAIFreeModelsAreDeclared(t *testing.T) {
	declared := map[string]bool{}
	for _, id := range GetProviderModels("cloudflare-ai") {
		declared[id] = true
	}
	for _, entry := range freeModelCatalog {
		if entry.Provider != "cloudflare-ai" || entry.FreeType == regimeDiscontinued {
			continue
		}
		if !declared[entry.ModelID] {
			t.Errorf("free model %s is not in the declared catalog", entry.ModelID)
		}
	}
}
