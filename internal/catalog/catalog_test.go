package catalog

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/ai-process/ktms/internal/observability"
	"github.com/ai-process/ktms/internal/proxydb"
)

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestEmbeddedCatalogParses(t *testing.T) {
	c := Default()
	if len(c.Models) == 0 {
		t.Fatal("empty catalog")
	}
	for _, v := range []string{"openai", "google", "anthropic"} {
		if !c.Covers(v) {
			t.Errorf("catalog does not cover %s", v)
		}
	}
	for _, e := range c.Models {
		for _, ref := range []string{e.Replacement, e.Successor} {
			if ref == "" {
				continue
			}
			// A replacement may be a model KTMS does not track (realtime, transcription).
			if r, ok := c.Lookup(e.Vendor, ref); ok && r.StatusAt(day(c.Verified)) != Active {
				t.Errorf("%s points at %s, which is %s", e.ID, ref, r.StatusAt(day(c.Verified)))
			}
		}
	}
}

func TestParseRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"no date":         "models: []",
		"bad status":      "verified: 2026-12-18\nsources: {x: y}\nmodels: [{vendor: x, id: a, status: gone}]",
		"dangling":        "verified: 2026-12-18\nsources: {x: y}\nmodels: [{vendor: x, id: a, status: redirected, redirect: b}]",
		"redirect loop":   "verified: 2026-12-18\nsources: {x: y}\nmodels: [{vendor: x, id: a, status: redirected, redirect: b}, {vendor: x, id: b, status: redirected, redirect: a}]",
		"duplicate alias": "verified: 2026-12-18\nsources: {x: y}\nmodels: [{vendor: x, id: a}, {vendor: x, id: b, aliases: [a]}]",
		"unordered":       "verified: 2026-12-18\nsources: {x: y}\nmodels: [{vendor: x, id: a, prices: [{in: 1}, {from: 2027-02-01, in: 2}, {from: 2027-01-01, in: 3}]}]",
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

const testDoc = `
verified: 2026-12-18
sources: {acme: https://example.test}
models:
  - {vendor: acme, id: new, prices: [{in: 1, out: 4, cache_read: 0.1}]}
  - vendor: acme
    id: rising
    prices:
      - {in: 1, out: 4}
      - {from: 2027-01-01, in: 2, out: 8}
  - {vendor: acme, id: old, aliases: [old-2025], successor: new, prices: [{in: 3, out: 12}]}
  - {vendor: acme, id: dying, status: deprecated, shutdown: 2027-01-14, replacement: new, prices: [{in: 0.5, out: 2}]}
  - {vendor: acme, id: far, status: deprecated, shutdown: 2028-05-14, replacement: new}
  - {vendor: acme, id: gone, aliases: [gone-2025, gone-2024], status: retired, shutdown: 2026-12-11, replacement: new}
  - {vendor: acme, id: moved, status: redirected, since: 2026-12-01, redirect: new}
`

func model(id string, in, out float64) *proxydb.Model {
	return &proxydb.Model{ID: id, Vendor: "acme", PriceInPerMtok: in, PriceOutPerMtok: out, Enabled: true}
}

func TestCheck(t *testing.T) {
	c, err := Parse([]byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	models := []*proxydb.Model{
		{ID: "new", Vendor: "acme", PriceInPerMtok: 1, PriceOutPerMtok: 4, PriceCacheReadPerMtok: 0.1, Enabled: true},
		{ID: "gone-2025", Vendor: "acme", PriceInPerMtok: 1},
		{ID: "gone-2024", Vendor: "acme", PriceInPerMtok: 1, Endpoint: "https://gateway.test/v1", Enabled: true},
		model("rising", 1, 4),
		model("old-2025", 3, 12),
		model("dying", 0.5, 2),
		model("far", 1, 1),
		model("gone", 1, 1),
		model("moved", 0.3, 2.5),
		model("mystery", 1, 1),
		{ID: "local-thing", Vendor: "ollama"},
	}
	got := map[string][]Kind{}
	for _, f := range c.Check(models, day("2026-12-18"), 30*24*time.Hour) {
		got[f.Model] = append(got[f.Model], f.Kind)
	}
	want := map[string][]Kind{
		"rising":   {KindPriceChange},
		"old-2025": {KindSuperseded},
		"dying":    {KindShutdownSoon},
		"far":      {KindDeprecated},
		"gone":     {KindRetired},
		"moved":    {KindRedirected, KindPriceMismatch},
		"mystery":  {KindUnknown},
	}
	for id, kinds := range want {
		if strings.Join(kindStrings(got[id]), ",") != strings.Join(kindStrings(kinds), ",") {
			t.Errorf("%s: got %v, want %v", id, got[id], kinds)
		}
	}
	for _, id := range []string{"new", "local-thing", "gone-2025", "gone-2024"} {
		if len(got[id]) > 0 {
			t.Errorf("%s: unexpected findings %v", id, got[id])
		}
	}
	// On the day of the price change the drift is current.
	fs := c.Check([]*proxydb.Model{model("rising", 1, 4)}, day("2027-01-01"), 0)
	if len(fs) != 1 || fs[0].Kind != KindPriceMismatch || len(fs[0].Prices) != 2 {
		t.Fatalf("after the change: %+v", fs)
	}
}

func kindStrings(ks []Kind) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

// Defaults count: an Anthropic model without a cache price is charged 0.1x
// input for reads, which matches a list price of 0.1x.
func TestCheckComparesEffectivePrices(t *testing.T) {
	c, err := Parse([]byte(`
verified: 2026-12-18
sources: {anthropic: x}
models: [{vendor: anthropic, id: m, prices: [{in: 2, out: 10, cache_read: 0.2, cache_write: 2.5, batch_in: 1, batch_out: 5}]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	m := &proxydb.Model{ID: "m", Vendor: "anthropic", PriceInPerMtok: 2, PriceOutPerMtok: 10, Enabled: true}
	if fs := c.Check([]*proxydb.Model{m}, day("2026-12-18"), 0); len(fs) != 0 {
		t.Fatalf("defaults flagged: %+v", fs)
	}
}

func TestWatcherAppliesPrices(t *testing.T) {
	c, err := Parse([]byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	stored := []*proxydb.Model{model("moved", 0.3, 2.5), model("gone", 1, 1)}
	var applied []string
	var got proxydb.ModelPrices
	w := &Watcher{
		Catalog: c,
		Load:    func(context.Context) ([]*proxydb.Model, error) { return stored, nil },
		Horizon: 30 * 24 * time.Hour,
		Now:     func() time.Time { return day("2026-12-18") },
		Apply: func(_ context.Context, id string, p proxydb.ModelPrices) error {
			applied, got = append(applied, id), p
			return nil
		},
	}
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0] != "moved" || got.In == nil || *got.In != 1 || *got.Out != 4 || *got.CacheRead != 0.1 {
		t.Fatalf("applied %v %+v", applied, got)
	}
	if v := testutil.ToFloat64(observability.ModelPriceMismatch.WithLabelValues("moved")); v != 0 {
		t.Errorf("mismatch gauge after apply = %v", v)
	}
	if v := testutil.ToFloat64(observability.ModelLifecycle.WithLabelValues("gone", "acme", "retired")); v != 1 {
		t.Errorf("lifecycle gauge = %v", v)
	}
	if v := testutil.ToFloat64(observability.ModelShutdownTimestamp.WithLabelValues("gone")); v != float64(day("2026-12-11").Unix()) {
		t.Errorf("shutdown gauge = %v", v)
	}

	w.Apply = nil
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := testutil.ToFloat64(observability.ModelPriceMismatch.WithLabelValues("moved")); v != 1 {
		t.Errorf("mismatch gauge without apply = %v", v)
	}
}

func TestWatcherNextChangeAndStaleSeries(t *testing.T) {
	c, err := Parse([]byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	// Gauges are global; drop what other tests exported.
	observability.ModelLifecycle.Reset()
	observability.ModelShutdownTimestamp.Reset()
	observability.ModelPriceMismatch.Reset()
	stored := []*proxydb.Model{model("rising", 1, 4), model("dying", 0.5, 2)}
	w := &Watcher{
		Catalog: c, Horizon: 24 * time.Hour,
		Load: func(context.Context) ([]*proxydb.Model, error) { return stored, nil },
		Now:  func() time.Time { return day("2026-12-18") },
	}
	next, err := w.runOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !next.Equal(day("2027-01-01")) {
		t.Errorf("next change = %v, want the price change on 2027-01-01", next)
	}
	if testutil.CollectAndCount(observability.ModelShutdownTimestamp) != 1 {
		t.Fatalf("shutdown series = %d, want 1", testutil.CollectAndCount(observability.ModelShutdownTimestamp))
	}
	stored = []*proxydb.Model{model("rising", 1, 4)}
	if _, err := w.runOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(observability.ModelShutdownTimestamp); n != 0 {
		t.Errorf("shutdown series after the model went = %d, want 0", n)
	}
	if n := testutil.CollectAndCount(observability.ModelLifecycle); n != 1 {
		t.Errorf("lifecycle series = %d, want 1", n)
	}
}
