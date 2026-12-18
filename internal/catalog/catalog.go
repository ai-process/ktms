// Package catalog knows the vendors' model lifecycle and list prices, as
// shipped with this release, and checks a model registry against them.
package catalog

import (
	_ "embed"
	"fmt"
	"sort"
	"time"

	"go.yaml.in/yaml/v3"
)

//go:embed models.yaml
var embedded []byte

// Status is a model's place in its vendor's lifecycle.
type Status string

const (
	Active     Status = "active"
	Deprecated Status = "deprecated" // announced; serves until its shutdown date
	Redirected Status = "redirected" // the vendor serves another model under this id, at that model's prices
	Retired    Status = "retired"
)

// Prices are list prices in USD per million tokens; zero means the vendor
// page states none, and the field is not checked.
type Prices struct {
	From       string  `yaml:"from,omitempty" json:"from,omitempty"`
	In         float64 `yaml:"in,omitempty" json:"in,omitempty"`
	Out        float64 `yaml:"out,omitempty" json:"out,omitempty"`
	CacheRead  float64 `yaml:"cache_read,omitempty" json:"cache_read,omitempty"`
	CacheWrite float64 `yaml:"cache_write,omitempty" json:"cache_write,omitempty"`
	BatchIn    float64 `yaml:"batch_in,omitempty" json:"batch_in,omitempty"`
	BatchOut   float64 `yaml:"batch_out,omitempty" json:"batch_out,omitempty"`

	from time.Time
}

// Entry is one vendor model.
type Entry struct {
	Vendor      string   `yaml:"vendor"`
	ID          string   `yaml:"id"`
	Aliases     []string `yaml:"aliases"`
	Status      Status   `yaml:"status"`
	Shutdown    string   `yaml:"shutdown"`
	Since       string   `yaml:"since"`
	Redirect    string   `yaml:"redirect"`
	Replacement string   `yaml:"replacement"`
	Successor   string   `yaml:"successor"`
	Prices      []Prices `yaml:"prices"`

	shutdown time.Time
}

// Catalog is the parsed model list.
type Catalog struct {
	Verified string            `yaml:"verified"`
	Sources  map[string]string `yaml:"sources"`
	Models   []*Entry          `yaml:"models"`

	index map[string]*Entry
}

var builtin *Catalog

func init() {
	c, err := Parse(embedded)
	if err != nil {
		panic(fmt.Sprintf("catalog: embedded models.yaml: %v", err))
	}
	builtin = c
}

// Default is the catalog built into this binary.
func Default() *Catalog { return builtin }

// Parse reads and validates a catalog document.
func Parse(data []byte) (*Catalog, error) {
	var c Catalog
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if _, err := time.Parse(time.DateOnly, c.Verified); err != nil {
		return nil, fmt.Errorf("verified: %w", err)
	}
	c.index = make(map[string]*Entry)
	for _, e := range c.Models {
		if e.Vendor == "" || e.ID == "" {
			return nil, fmt.Errorf("entry %q: vendor and id are required", e.ID)
		}
		if e.Status == "" {
			e.Status = Active
		}
		switch e.Status {
		case Active, Deprecated, Retired:
		case Redirected:
			if e.Redirect == "" {
				return nil, fmt.Errorf("%s: redirected without a target", e.ID)
			}
		default:
			return nil, fmt.Errorf("%s: unknown status %q", e.ID, e.Status)
		}
		if e.Shutdown != "" {
			t, err := time.Parse(time.DateOnly, e.Shutdown)
			if err != nil {
				return nil, fmt.Errorf("%s: shutdown: %w", e.ID, err)
			}
			e.shutdown = t
		}
		for i := range e.Prices {
			p := &e.Prices[i]
			if p.From == "" {
				if i > 0 {
					return nil, fmt.Errorf("%s: only the first price may omit from", e.ID)
				}
				continue
			}
			t, err := time.Parse(time.DateOnly, p.From)
			if err != nil {
				return nil, fmt.Errorf("%s: price from: %w", e.ID, err)
			}
			p.from = t
		}
		if !sort.SliceIsSorted(e.Prices, func(i, j int) bool { return e.Prices[i].from.Before(e.Prices[j].from) }) {
			return nil, fmt.Errorf("%s: prices out of date order", e.ID)
		}
		for _, id := range append([]string{e.ID}, e.Aliases...) {
			k := key(e.Vendor, id)
			if _, dup := c.index[k]; dup {
				return nil, fmt.Errorf("%s/%s listed twice", e.Vendor, id)
			}
			c.index[k] = e
		}
	}
	// One hop only: a redirect to a redirected id could loop in PricesAt.
	for _, e := range c.Models {
		if e.Redirect != "" {
			target, ok := c.index[key(e.Vendor, e.Redirect)]
			if !ok {
				return nil, fmt.Errorf("%s: redirect target %s not in the catalog", e.ID, e.Redirect)
			}
			if target.Redirect != "" {
				return nil, fmt.Errorf("%s: redirect target %s is redirected too", e.ID, e.Redirect)
			}
		}
	}
	return &c, nil
}

func key(vendor, id string) string { return vendor + "/" + id }

// Covers reports whether the catalog tracks this vendor's models at all.
func (c *Catalog) Covers(vendor string) bool {
	_, ok := c.Sources[vendor]
	return ok
}

// Lookup finds a model by id or dated alias.
func (c *Catalog) Lookup(vendor, id string) (*Entry, bool) {
	e, ok := c.index[key(vendor, id)]
	return e, ok
}

// StatusAt is the status on a day: past its shutdown date a model is retired.
func (e *Entry) StatusAt(t time.Time) Status {
	if !e.shutdown.IsZero() && !t.Before(e.shutdown) {
		return Retired
	}
	return e.Status
}

// ShutdownAt is the vendor's shutdown date, if one is announced.
func (e *Entry) ShutdownAt() (time.Time, bool) { return e.shutdown, !e.shutdown.IsZero() }

// PricesAt are the prices billed on a day. A redirected id bills at its
// target's prices.
func (c *Catalog) PricesAt(e *Entry, t time.Time) (Prices, bool) {
	if e.Redirect != "" {
		if target, ok := c.Lookup(e.Vendor, e.Redirect); ok && target != e {
			return c.PricesAt(target, t)
		}
	}
	var cur Prices
	found := false
	for _, p := range e.Prices {
		if p.from.After(t) {
			break
		}
		cur, found = p, true
	}
	return cur, found
}

// NextPriceChange is the first dated price after t, if any.
func (c *Catalog) NextPriceChange(e *Entry, t time.Time) (Prices, bool) {
	if e.Redirect != "" {
		if target, ok := c.Lookup(e.Vendor, e.Redirect); ok && target != e {
			return c.NextPriceChange(target, t)
		}
	}
	for _, p := range e.Prices {
		if p.from.After(t) {
			return p, true
		}
	}
	return Prices{}, false
}

// FromTime is the day the prices take effect; zero for the first one.
func (p Prices) FromTime() time.Time { return p.from }
