package seed

import (
	"slices"
	"testing"
	"time"

	"github.com/ai-process/ktms/internal/catalog"
	"github.com/ai-process/ktms/internal/registry"
)

func TestDefaultModelsAndRulesValidation(t *testing.T) {
	models := DefaultModels()
	if len(models) == 0 {
		t.Fatal("expected at least one default model")
	}

	testCases := []struct {
		name          string
		activeVendors []string
	}{
		{name: "no active vendors", activeVendors: nil},
		{name: "openai only", activeVendors: []string{registry.VendorOpenAI}},
		{name: "google only", activeVendors: []string{registry.VendorGoogle}},
		{name: "anthropic only", activeVendors: []string{registry.VendorAnthropic}},
		{name: "all vendors", activeVendors: []string{registry.VendorOpenAI, registry.VendorGoogle, registry.VendorAnthropic}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			rules := DefaultRules(models, tc.activeVendors)
			if len(rules) == 0 {
				t.Fatal("expected at least one default rule")
			}
			if err := registry.Validate(models, rules); err != nil {
				t.Fatalf("registry.Validate failed: %v", err)
			}
		})
	}
}

func TestEmbeddingModelsExcludedFromGenerationRules(t *testing.T) {
	models := DefaultModels()
	rules := DefaultRules(models, []string{registry.VendorOpenAI, registry.VendorGoogle})

	for _, r := range rules {
		for _, modelID := range r.Use {
			if modelID == "text-embedding-3-small" || modelID == "gemini-embedding-2" {
				t.Errorf("rule %s unexpectedly includes embedding model %s", r.Name, modelID)
			}
		}
	}
}

func TestDefaultRulesChainOrder(t *testing.T) {
	models := DefaultModels()

	// When openai is active, openai models should precede other models in the low chain.
	rulesOpenAI := DefaultRules(models, []string{registry.VendorOpenAI})
	for _, r := range rulesOpenAI {
		if r.Effort == registry.EffortLow {
			if len(r.Use) == 0 {
				t.Fatal("expected non-empty low chain")
			}
			if r.Use[0] != "gpt-6-luna" {
				t.Errorf("expected gpt-6-luna to be first in low chain, got %s", r.Use[0])
			}
		}
	}

	// When google is active, gemini models should precede other models in the low chain.
	rulesGemini := DefaultRules(models, []string{registry.VendorGoogle})
	for _, r := range rulesGemini {
		if r.Effort == registry.EffortLow {
			if len(r.Use) == 0 {
				t.Fatal("expected non-empty low chain")
			}
			if r.Use[0] != "gemini-3.5-flash-lite" {
				t.Errorf("expected gemini-3.5-flash-lite to be first in low chain, got %s", r.Use[0])
			}
		}
	}
}

func TestDefaultRulesPutTheModelMadeForTheEffortFirst(t *testing.T) {
	chains := map[string][]string{}
	for _, r := range DefaultRules(DefaultModels(), []string{registry.VendorOpenAI}) {
		chains[r.Name] = r.Use
	}
	want := map[string][]string{
		"default-low":    {"gpt-6-luna"},
		"default-medium": {"gpt-6.2-sol", "gpt-6-luna"},
		"default-high":   {"gpt-6.2-sol", "gpt-6-luna"},
	}
	for name, w := range want {
		if got := chains[name]; !slices.Equal(got[:len(w)], w) {
			t.Errorf("%s starts with %v, want %v", name, got, w)
		}
	}

	// With every vendor, high tries the models made for it before the cheap ones.
	for _, r := range DefaultRules(DefaultModels(), []string{registry.VendorOpenAI, registry.VendorGoogle, registry.VendorAnthropic}) {
		if r.Name == "default-high" && !slices.Equal(r.Use[:3], []string{"gpt-6.2-sol", "gemini-4-hydrogen", "claude-sonnet-5-5"}) {
			t.Errorf("default-high = %v", r.Use)
		}
	}
}

// The seed carries the vendors' current models at their list prices, and none
// of them shuts down within 90 days of the catalog date. Announced price
// changes are left to the check: the seed bills today's prices.
func TestDefaultModelsMatchCatalog(t *testing.T) {
	cat := catalog.Default()
	verified, err := time.Parse(time.DateOnly, cat.Verified)
	if err != nil {
		t.Fatal(err)
	}
	models := DefaultModels()
	for _, m := range models {
		if _, ok := cat.Lookup(m.Vendor, m.ID); !ok {
			t.Errorf("%s/%s is not in the model catalog", m.Vendor, m.ID)
		}
	}
	for _, f := range cat.Check(models, verified, 90*24*time.Hour) {
		if f.Kind == catalog.KindPriceChange {
			continue
		}
		t.Errorf("%s: %s: %s", f.Model, f.Kind, f.Message)
	}
}
