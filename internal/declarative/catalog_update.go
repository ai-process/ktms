package declarative

import (
	"bytes"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/catalog"
	"github.com/ai-process/ktms/internal/proxydb"
	"github.com/ai-process/ktms/internal/registry"
)

// FromLive is the live configuration as Export would write it, parsed back.
func FromLive(live *State) (*Config, error) {
	var b bytes.Buffer
	if err := Export(live, &b); err != nil {
		return nil, err
	}
	return Parse(b.Bytes())
}

// only keeps the named sections managed, so a plan touches nothing else.
func (c *Config) only(sections map[string]bool) {
	for s := range c.managed {
		c.managed[s] = sections[s]
	}
}

// CatalogOptions tune UpdateFromCatalog.
type CatalogOptions struct {
	Now     time.Time
	Horizon time.Duration // replace models that shut down within it
	Newer   bool          // also move active models to the vendor's newer one
}

// Replacement is one model UpdateFromCatalog takes out of service.
type Replacement struct {
	Old, New string
	Reason   string
	Created  bool // New was not configured yet: a copy of Old with New's prices
}

// CatalogUpdate is the configuration `ktms models update` plans.
type CatalogUpdate struct {
	Config       *Config
	Replacements []Replacement
	Prices       []string // models whose prices follow the catalog
	Notes        []string // what it left for a person to do
}

// UpdateFromCatalog rewrites the live configuration to follow the catalog:
// a model that is shut down, shuts down within the horizon or is redirected
// gives way to its replacement in rules, team and key allowlists and is
// disabled; prices of the remaining models follow the vendor's list.
func UpdateFromCatalog(live *State, cat *catalog.Catalog, opt CatalogOptions) (*CatalogUpdate, error) {
	cfg, err := FromLive(live)
	if err != nil {
		return nil, fmt.Errorf("read the live configuration: %w", err)
	}
	u := &CatalogUpdate{Config: cfg}
	touched := map[string]bool{}
	byID := map[string]*pb.ModelSpec{}
	for _, m := range cfg.Models {
		byID[m.GetId()] = m
	}

	for _, f := range cat.Check(catalog.FromSpecs(cfg.Models), opt.Now, opt.Horizon) {
		switch f.Kind {
		case catalog.KindRetired, catalog.KindShutdownSoon, catalog.KindRedirected:
		case catalog.KindSuperseded:
			if !opt.Newer {
				continue
			}
		default:
			continue
		}
		old := byID[f.Model]
		if slices.Contains(old.GetCapabilities(), registry.CapabilityEmbedding) {
			u.Notes = append(u.Notes, fmt.Sprintf("%s: %s. Not replaced: vectors of %s do not mix with its own, so the switch needs a re-embedding", f.Model, f.Message, orNone(f.Replacement)))
			continue
		}
		next, ok := activeReplacement(cat, f.Vendor, f.Replacement, opt)
		if !ok {
			u.Notes = append(u.Notes, fmt.Sprintf("%s: %s. The catalog names no replacement in service: choose one by hand", f.Model, f.Message))
			continue
		}
		r := Replacement{Old: f.Model, New: next, Reason: f.Message}
		nm := byID[next]
		switch {
		case nm == nil:
			nm = proto.Clone(old).(*pb.ModelSpec)
			nm.Id, nm.Enabled = next, true
			clearPrices(nm)
			cfg.Models = append(cfg.Models, nm)
			byID[next] = nm
			r.Created = true
			if _, ok := cat.Lookup(f.Vendor, next); !ok {
				u.Notes = append(u.Notes, fmt.Sprintf("%s: the catalog has no prices for it; set them, or usage is billed at zero", next))
			}
		case !nm.GetEnabled():
			nm.Enabled = true
		}
		old.Enabled = false
		touched["models"] = true
		if replaceInRules(cfg.Rules, f.Model, next) {
			touched["rules"] = true
		}
		if replaceInAllowlists(cfg, f.Model, next) {
			touched["organizations"] = true
		}
		if replaceInKeys(cfg, f.Model, next) {
			touched["api_keys"] = true
		}
		for _, l := range cfg.UserRateLimits {
			if l.GetModelId() == f.Model {
				u.Notes = append(u.Notes, fmt.Sprintf("user rate limit %s/%s: move it to %s by hand", l.GetUserId(), f.Model, next))
			}
		}
		u.Replacements = append(u.Replacements, r)
	}

	// Prices after replacements, so a model created above gets its list prices too.
	for _, f := range cat.Check(catalog.FromSpecs(cfg.Models), opt.Now, opt.Horizon) {
		if f.Kind != catalog.KindPriceMismatch {
			continue
		}
		setPrices(byID[f.Model], catalog.PriceUpdate(f.Prices))
		touched["models"] = true
		u.Prices = append(u.Prices, f.Model)
	}
	cfg.only(touched)
	return u, nil
}

// activeReplacement follows the catalog's replacements to a model that stays
// in service past the horizon. A model the catalog does not know is taken at
// the vendor's word.
func activeReplacement(cat *catalog.Catalog, vendor, id string, opt CatalogOptions) (string, bool) {
	for range 5 {
		if id == "" {
			return "", false
		}
		e, ok := cat.Lookup(vendor, id)
		if !ok {
			return id, true
		}
		switch e.StatusAt(opt.Now) {
		case catalog.Retired:
			id = e.Replacement
			continue
		case catalog.Redirected:
			id = e.Redirect
			continue
		case catalog.Deprecated:
			if at, ok := e.ShutdownAt(); ok && at.Sub(opt.Now) <= opt.Horizon {
				id = e.Replacement
				continue
			}
		}
		return e.ID, true
	}
	return "", false
}

// replaceInRules puts next where old stood in each chain. A chain that has
// next already drops old and gives its weight to next.
func replaceInRules(rules []*pb.RuleSpec, old, next string) bool {
	changed := false
	for _, r := range rules {
		if r.GetShadowModel() == old {
			r.ShadowModel = next
			changed = true
		}
		i := slices.Index(r.Use, old)
		if i < 0 {
			continue
		}
		changed = true
		j := slices.Index(r.Use, next)
		if j < 0 {
			r.Use[i] = next
			continue
		}
		r.Use = slices.Delete(r.Use, i, i+1)
		if len(r.Weights) == len(r.Use)+1 {
			r.Weights[j] += r.Weights[i]
			r.Weights = slices.Delete(r.Weights, i, i+1)
		}
	}
	return changed
}

// replaceInAllowlists lets a team that may call old call next as well.
func replaceInAllowlists(cfg *Config, old, next string) bool {
	changed := false
	for oi := range cfg.Organizations {
		for ti := range cfg.Organizations[oi].Teams {
			t := &cfg.Organizations[oi].Teams[ti]
			if slices.Contains(t.AllowedModels, old) && !slices.Contains(t.AllowedModels, next) {
				t.AllowedModels = append(t.AllowedModels, next)
				changed = true
			}
		}
	}
	return changed
}

// replaceInKeys does the same for client key policies.
func replaceInKeys(cfg *Config, old, next string) bool {
	changed := false
	for i := range cfg.APIKeys {
		p := cfg.APIKeys[i].Policy
		if p != nil && slices.Contains(p.AllowedModels, old) && !slices.Contains(p.AllowedModels, next) {
			p.AllowedModels = append(p.AllowedModels, next)
			changed = true
		}
	}
	return changed
}

// clearPrices drops the copied model's prices: zero means the vendor default
// until the catalog's list prices are set.
func clearPrices(m *pb.ModelSpec) {
	m.PriceInPerMtok, m.PriceOutPerMtok = 0, 0
	m.PriceInPeakPerMtok, m.PriceOutPeakPerMtok = 0, 0
	m.PriceInBatchPerMtok, m.PriceOutBatchPerMtok = 0, 0
	m.PriceCacheReadPerMtok, m.PriceCacheWritePerMtok = 0, 0
	m.PricePerMillionChars = 0
}

func setPrices(m *pb.ModelSpec, p proxydb.ModelPrices) {
	set := func(dst *float64, v *float64) {
		if v != nil {
			*dst = *v
		}
	}
	set(&m.PriceInPerMtok, p.In)
	set(&m.PriceOutPerMtok, p.Out)
	set(&m.PriceCacheReadPerMtok, p.CacheRead)
	set(&m.PriceCacheWritePerMtok, p.CacheWrite)
	set(&m.PriceInBatchPerMtok, p.BatchIn)
	set(&m.PriceOutBatchPerMtok, p.BatchOut)
}

func orNone(id string) string {
	if id == "" {
		return "a replacement"
	}
	return id
}
