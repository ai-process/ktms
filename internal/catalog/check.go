package catalog

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/proxydb"
)

// Severity orders findings: errors break calls now, warnings cost money or
// will break calls, info is advice.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Kind names what a finding is about.
type Kind string

const (
	KindRetired       Kind = "retired"
	KindRedirected    Kind = "redirected"
	KindShutdownSoon  Kind = "shutdown_soon"
	KindDeprecated    Kind = "deprecated"
	KindPriceMismatch Kind = "price_mismatch"
	KindPriceChange   Kind = "price_change"
	KindSuperseded    Kind = "superseded"
	KindUnknown       Kind = "unknown"
)

// PriceDiff is one price field that differs from the vendor's list price.
type PriceDiff struct {
	Field string  `json:"field"`
	Have  float64 `json:"have"`
	Want  float64 `json:"want"`
}

// Finding is one thing to act on for one configured model.
type Finding struct {
	Model       string      `json:"model"`
	Vendor      string      `json:"vendor"`
	Kind        Kind        `json:"kind"`
	Severity    Severity    `json:"severity"`
	Message     string      `json:"message"`
	Replacement string      `json:"replacement,omitempty"`
	Shutdown    string      `json:"shutdown,omitempty"`
	Prices      []PriceDiff `json:"prices,omitempty"`
}

var severityRank = map[Severity]int{SeverityError: 0, SeverityWarning: 1, SeverityInfo: 2}

// Check compares configured models with the catalog on day now. Shutdowns and
// price changes closer than horizon are reported ahead of time.
func (c *Catalog) Check(models []*proxydb.Model, now time.Time, horizon time.Duration) []Finding {
	var out []Finding
	for _, m := range Checked(c, models) {
		e, ok := c.Lookup(m.Vendor, m.ID)
		if !ok {
			out = append(out, Finding{Model: m.ID, Vendor: m.Vendor, Kind: KindUnknown, Severity: SeverityInfo,
				Message: fmt.Sprintf("not in the model catalog of %s", c.Verified)})
			continue
		}
		out = append(out, c.checkEntry(m, e, now, horizon)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Severity != out[j].Severity {
			return severityRank[out[i].Severity] < severityRank[out[j].Severity]
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Checked keeps the enabled models the vendor serves itself: a model behind
// its own endpoint (a gateway, a proxy) has that service's prices and schedule.
func Checked(c *Catalog, models []*proxydb.Model) []*proxydb.Model {
	var out []*proxydb.Model
	for _, m := range models {
		if m.Enabled && m.Endpoint == "" && c.Covers(m.Vendor) {
			out = append(out, m)
		}
	}
	return out
}

func (c *Catalog) checkEntry(m *proxydb.Model, e *Entry, now time.Time, horizon time.Duration) []Finding {
	base := Finding{Model: m.ID, Vendor: m.Vendor, Replacement: e.Replacement, Shutdown: e.Shutdown}
	with := func(k Kind, s Severity, msg string) Finding {
		f := base
		f.Kind, f.Severity, f.Message = k, s, msg
		return f
	}
	var out []Finding
	switch e.StatusAt(now) {
	case Retired:
		return []Finding{with(KindRetired, SeverityError, "shut down by the vendor"+on(e.Shutdown)+instead(e.Replacement))}
	case Redirected:
		f := with(KindRedirected, SeverityWarning,
			fmt.Sprintf("the vendor serves %s under this id%s, billed at its prices", e.Redirect, since(e.Since)))
		f.Replacement = e.Redirect
		out = append(out, f)
	case Deprecated:
		if at, ok := e.ShutdownAt(); ok && at.Sub(now) <= horizon {
			days := int(math.Ceil(at.Sub(now).Hours() / 24))
			out = append(out, with(KindShutdownSoon, SeverityWarning,
				fmt.Sprintf("shuts down on %s, in %d days%s", e.Shutdown, days, instead(e.Replacement))))
		} else {
			out = append(out, with(KindDeprecated, SeverityInfo, "deprecated"+shutsDown(e.Shutdown)+instead(e.Replacement)))
		}
	case Active:
		if e.Successor != "" {
			f := with(KindSuperseded, SeverityInfo, "the vendor has a newer model: "+e.Successor)
			f.Replacement = e.Successor
			out = append(out, f)
		}
	}
	if want, ok := c.PricesAt(e, now); ok {
		if diffs := priceDiffs(m, want); len(diffs) > 0 {
			f := with(KindPriceMismatch, SeverityWarning, "prices differ from the vendor's list: "+formatDiffs(diffs))
			f.Prices = diffs
			out = append(out, f)
		}
	}
	if next, ok := c.NextPriceChange(e, now); ok && next.FromTime().Sub(now) <= horizon {
		if diffs := priceDiffs(m, next); len(diffs) > 0 {
			f := with(KindPriceChange, SeverityInfo, fmt.Sprintf("from %s: %s", next.From, formatDiffs(diffs)))
			f.Prices = diffs
			out = append(out, f)
		}
	}
	return out
}

// priceDiffs compares the prices KTMS charges, defaults included, with the
// fields the vendor states.
func priceDiffs(m *proxydb.Model, want Prices) []PriceDiff {
	var diffs []PriceDiff
	add := func(field string, have, w float64) {
		if w > 0 && !same(have, w) {
			diffs = append(diffs, PriceDiff{Field: field, Have: have, Want: w})
		}
	}
	add("in", m.PriceInPerMtok, want.In)
	add("out", m.PriceOutPerMtok, want.Out)
	add("cache_read", m.CacheReadPerMtok(), want.CacheRead)
	add("cache_write", m.CacheWritePerMtok(), want.CacheWrite)
	add("batch_in", m.BatchPriceInPerMtok(), want.BatchIn)
	add("batch_out", m.BatchPriceOutPerMtok(), want.BatchOut)
	return diffs
}

func same(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }

func formatDiffs(diffs []PriceDiff) string {
	parts := make([]string, len(diffs))
	for i, d := range diffs {
		parts[i] = fmt.Sprintf("%s %g → %g", d.Field, d.Have, d.Want)
	}
	return strings.Join(parts, ", ")
}

func on(date string) string {
	if date == "" {
		return ""
	}
	return " on " + date
}

func since(date string) string {
	if date == "" {
		return ""
	}
	return " since " + date
}

func shutsDown(date string) string {
	if date == "" {
		return ""
	}
	return ", shuts down on " + date
}

func instead(replacement string) string {
	if replacement == "" {
		return ""
	}
	return "; replace with " + replacement
}

// PriceUpdate is the price columns a mismatch finding sets.
func PriceUpdate(diffs []PriceDiff) proxydb.ModelPrices {
	var p proxydb.ModelPrices
	for _, d := range diffs {
		v := d.Want
		switch d.Field {
		case "in":
			p.In = &v
		case "out":
			p.Out = &v
		case "cache_read":
			p.CacheRead = &v
		case "cache_write":
			p.CacheWrite = &v
		case "batch_in":
			p.BatchIn = &v
		case "batch_out":
			p.BatchOut = &v
		}
	}
	return p
}

// FromSpecs turns Admin API model specs into what Check reads; the price
// defaults live on proxydb.Model.
func FromSpecs(ms []*pb.ModelSpec) []*proxydb.Model {
	out := make([]*proxydb.Model, len(ms))
	for i, m := range ms {
		out[i] = &proxydb.Model{
			ID:                     m.GetId(),
			Vendor:                 m.GetVendor(),
			Endpoint:               m.GetEndpoint(),
			Enabled:                m.GetEnabled(),
			PriceInPerMtok:         m.GetPriceInPerMtok(),
			PriceOutPerMtok:        m.GetPriceOutPerMtok(),
			PriceInBatchPerMtok:    m.GetPriceInBatchPerMtok(),
			PriceOutBatchPerMtok:   m.GetPriceOutBatchPerMtok(),
			PriceCacheReadPerMtok:  m.GetPriceCacheReadPerMtok(),
			PriceCacheWritePerMtok: m.GetPriceCacheWritePerMtok(),
		}
	}
	return out
}
