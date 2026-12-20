package declarative

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/catalog"
)

func catalogLive() *State {
	st := &State{Config: &pb.GetConfigResponse{
		Models: []*pb.ModelSpec{
			{Id: "gpt-4o", Vendor: "openai", Enabled: true, Rpm: 300, PriceInPerMtok: 2.5, PriceOutPerMtok: 10, PriceCacheReadPerMtok: 1.25},
			{Id: "gpt-4o-mini", Vendor: "openai", Enabled: true, PriceInPerMtok: 0.15, PriceOutPerMtok: 0.6, PriceCacheReadPerMtok: 0.075},
			{Id: "gpt-6.2-sol", Vendor: "openai", Enabled: true, PriceInPerMtok: 1, PriceOutPerMtok: 10, PriceInBatchPerMtok: 1, PriceOutBatchPerMtok: 5, PriceCacheReadPerMtok: 0.1},
			{Id: "claude-sonnet-4-5", Vendor: "anthropic", Enabled: true, PriceInPerMtok: 3, PriceOutPerMtok: 15},
			{Id: "claude-sonnet-5-5", Vendor: "anthropic", Enabled: false, PriceInPerMtok: 2, PriceOutPerMtok: 10, PriceCacheReadPerMtok: 0.1,
				PriceCacheWritePerMtok: 2.5, PriceInBatchPerMtok: 1, PriceOutBatchPerMtok: 5},
			{Id: "gemini-2.5-flash", Vendor: "google", Enabled: true, PriceInPerMtok: 0.3, PriceOutPerMtok: 2.5},
			{Id: "gemini-embedding-001", Vendor: "google", Enabled: true, Capabilities: []string{"embedding"}, PriceInPerMtok: 0.15, PriceInBatchPerMtok: 0.075},
			{Id: "llama", Vendor: "ollama", Enabled: true},
		},
		Rules: []*pb.RuleSpec{
			{Name: "high", Priority: 20, Enabled: true, Use: []string{"gpt-4o", "gpt-4o-mini", "claude-sonnet-4-5"}, Weights: []int32{50, 30, 20}},
			{Name: "google", Priority: 10, Enabled: true, Use: []string{"gemini-2.5-flash", "llama"}, ShadowModel: "gpt-4o-mini", ShadowPercentage: 5},
			{Name: "default", Priority: 1, Enabled: true, Use: []string{"gpt-4o-mini"}},
		},
		UserRateLimits: []*pb.UserRateLimitSpec{{UserId: "*", ModelId: "gpt-4o", Rpm: 30}},
	}}
	st.Orgs = []*pb.Organization{{Id: "o1", Name: "acme"}}
	st.Teams = []*pb.Team{{Id: "t1", OrgId: "o1", Name: "search", AllowedModels: []string{"gpt-4o-mini"}}}
	st.Keys = []*pb.APIKeyInfo{
		{Name: "bot", Scopes: []string{"generate"}, Policy: &pb.APIKeyPolicy{AllowedModels: []string{"claude-sonnet-4-5"}}},
		{Name: "console", Scopes: []string{"admin"}},
	}
	return st
}

var dec20 = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

func TestUpdateFromCatalog(t *testing.T) {
	live := catalogLive()
	u, err := UpdateFromCatalog(live, catalog.Default(), CatalogOptions{Now: dec20, Horizon: 90 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Replacement{}
	for _, r := range u.Replacements {
		got[r.Old] = r
	}
	want := map[string]string{"gpt-4o": "gpt-6-luna", "gpt-4o-mini": "gpt-6-luna", "claude-sonnet-4-5": "claude-sonnet-5-5", "gemini-2.5-flash": "gemini-3.5-flash-lite"}
	if len(got) != len(want) {
		t.Fatalf("replacements = %+v, want %v", u.Replacements, want)
	}
	for old, next := range want {
		if got[old].New != next {
			t.Errorf("%s → %q, want %s", old, got[old].New, next)
		}
	}
	if got["claude-sonnet-4-5"].Created || !got["gpt-4o"].Created {
		t.Errorf("created: sonnet %v (configured already), gpt-4o %v (new)", got["claude-sonnet-4-5"].Created, got["gpt-4o"].Created)
	}

	models := map[string]*pb.ModelSpec{}
	for _, m := range u.Config.Models {
		models[m.GetId()] = m
	}
	for _, id := range []string{"gpt-4o", "gpt-4o-mini", "claude-sonnet-4-5", "gemini-2.5-flash"} {
		if models[id].GetEnabled() {
			t.Errorf("%s still enabled", id)
		}
	}
	luna := models["gpt-6-luna"]
	if !luna.GetEnabled() || luna.GetRpm() != 300 || luna.GetPriceInPerMtok() != 0.10 || luna.GetPriceCacheReadPerMtok() != 0.01 || luna.GetPriceInBatchPerMtok() != 0.05 {
		t.Errorf("gpt-6-luna = %v; want gpt-4o's settings with luna's list prices", luna)
	}
	if !models["claude-sonnet-5-5"].GetEnabled() {
		t.Error("claude-sonnet-5-5 not enabled")
	}
	if m := models["gemini-3.5-flash-lite"]; m.GetPriceInPerMtok() != 0.30 || m.GetPriceOutPerMtok() != 2.50 {
		t.Errorf("gemini-3.5-flash-lite prices = %v", m)
	}
	if m := models["gpt-6.2-sol"]; m.GetPriceInPerMtok() != 2 || !slices.Contains(u.Prices, "gpt-6.2-sol") {
		t.Errorf("gpt-6.2-sol in = %v, prices fixed for %v", m.GetPriceInPerMtok(), u.Prices)
	}
	if !models["gemini-embedding-001"].GetEnabled() {
		t.Error("an embedding model outside the horizon must stay")
	}

	rules := map[string]*pb.RuleSpec{}
	for _, r := range u.Config.Rules {
		rules[r.GetName()] = r
	}
	if r := rules["high"]; !slices.Equal(r.Use, []string{"gpt-6-luna", "claude-sonnet-5-5"}) || !slices.Equal(r.Weights, []int32{80, 20}) {
		t.Errorf("high = %v %v; gpt-4o-mini's weight goes to gpt-6-luna", r.Use, r.Weights)
	}
	if r := rules["google"]; !slices.Equal(r.Use, []string{"gemini-3.5-flash-lite", "llama"}) || r.ShadowModel != "gpt-6-luna" {
		t.Errorf("google = %v shadow %s", r.Use, r.ShadowModel)
	}
	if r := rules["default"]; !slices.Equal(r.Use, []string{"gpt-6-luna"}) {
		t.Errorf("default = %v", r.Use)
	}
	if tm := u.Config.Organizations[0].Teams[0]; !slices.Equal(tm.AllowedModels, []string{"gpt-4o-mini", "gpt-6-luna"}) {
		t.Errorf("team allows %v", tm.AllowedModels)
	}
	for _, k := range u.Config.APIKeys {
		if k.Name == "bot" && !slices.Equal(k.Policy.AllowedModels, []string{"claude-sonnet-4-5", "claude-sonnet-5-5"}) {
			t.Errorf("bot allows %v", k.Policy.AllowedModels)
		}
	}
	if len(u.Notes) != 1 || !strings.Contains(u.Notes[0], "user rate limit */gpt-4o") {
		t.Errorf("notes = %q", u.Notes)
	}

	p, err := Build(u.Config, live, Options{Env: env(nil)})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	p.Write(&buf)
	out := buf.String()
	for _, s := range []string{"+ model gpt-6-luna", "+ model gemini-3.5-flash-lite", "~ model claude-sonnet-5-5", "~ model gpt-4o\n",
		"~ model gpt-6.2-sol", "~ rules", "~ team acme/search", "~ api key policy bot", "Plan: 2 to create"} {
		if !strings.Contains(out, s) {
			t.Errorf("plan lacks %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "llama") && strings.Contains(out, "model llama") {
		t.Errorf("plan changes a model the catalog does not cover:\n%s", out)
	}
}

func TestUpdateFromCatalogLeavesAMatchingConfigAlone(t *testing.T) {
	live := &State{Config: &pb.GetConfigResponse{
		Models: []*pb.ModelSpec{{Id: "gpt-6-luna", Vendor: "openai", Enabled: true, PriceInPerMtok: 0.1, PriceOutPerMtok: 0.5,
			PriceCacheReadPerMtok: 0.01, PriceInBatchPerMtok: 0.05, PriceOutBatchPerMtok: 0.25}},
		Rules: []*pb.RuleSpec{{Name: "default", Priority: 1, Enabled: true, Use: []string{"gpt-6-luna"}}},
	}}
	u, err := UpdateFromCatalog(live, catalog.Default(), CatalogOptions{Now: dec20, Horizon: 90 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Build(u.Config, live, Options{Env: env(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Empty() || len(u.Notes) > 0 {
		t.Fatalf("plan %v, notes %v; want nothing", p.Changes, u.Notes)
	}
}

func TestUpdateFromCatalogKeepsEmbeddings(t *testing.T) {
	live := catalogLive()
	u, err := UpdateFromCatalog(live, catalog.Default(), CatalogOptions{Now: dec20, Horizon: 3 * 365 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range u.Replacements {
		if r.Old == "gemini-embedding-001" {
			t.Fatal("an embedding model was replaced")
		}
	}
	if !slices.ContainsFunc(u.Notes, func(n string) bool {
		return strings.Contains(n, "gemini-embedding-001") && strings.Contains(n, "re-embedding")
	}) {
		t.Errorf("notes = %q; want the embedding model explained", u.Notes)
	}
}

func TestUpdateFromCatalogNewer(t *testing.T) {
	live := &State{Config: &pb.GetConfigResponse{
		Models: []*pb.ModelSpec{{Id: "claude-sonnet-4-6", Vendor: "anthropic", Enabled: true, PriceInPerMtok: 3, PriceOutPerMtok: 15}},
		Rules:  []*pb.RuleSpec{{Name: "default", Priority: 1, Enabled: true, Use: []string{"claude-sonnet-4-6"}}},
	}}
	opt := CatalogOptions{Now: dec20, Horizon: 90 * 24 * time.Hour}
	u, err := UpdateFromCatalog(live, catalog.Default(), opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Replacements) != 0 {
		t.Fatalf("without --newer an active model stays: %+v", u.Replacements)
	}
	opt.Newer = true
	if u, err = UpdateFromCatalog(live, catalog.Default(), opt); err != nil {
		t.Fatal(err)
	}
	if len(u.Replacements) != 1 || u.Replacements[0].New != "claude-sonnet-5-5" {
		t.Fatalf("with --newer: %+v", u.Replacements)
	}
}
