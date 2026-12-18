package catalog

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/ai-process/ktms/internal/observability"
	"github.com/ai-process/ktms/internal/proxydb"
)

// Watcher checks the configured models against the catalog on a schedule,
// exports the result as metrics and logs what needs the operator.
type Watcher struct {
	Catalog  *Catalog
	Load     func(ctx context.Context) ([]*proxydb.Model, error)
	Interval time.Duration
	Horizon  time.Duration
	// Apply, when set, writes the vendor's list prices over drifted ones.
	Apply func(ctx context.Context, id string, p proxydb.ModelPrices) error
	Now   func() time.Time

	// The series exported last time, to delete the ones that go away.
	lifecycle map[[3]string]bool
	shutdown  map[string]bool
	price     map[string]bool
}

// Run checks at once, then every Interval and on the day a price change or a
// shutdown takes effect, until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	for {
		next, err := w.runOnce(ctx)
		if err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("model catalog check failed")
		}
		wait := w.Interval
		if !next.IsZero() {
			// A minute past midnight UTC, so the new day's prices are current.
			if d := time.Until(next) + time.Minute; d < wait {
				wait = max(d, time.Minute)
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// RunOnce loads the models, applies price updates if enabled and refreshes
// the metrics.
func (w *Watcher) RunOnce(ctx context.Context) error {
	_, err := w.runOnce(ctx)
	return err
}

// runOnce returns the next day a checked model's price or status changes.
func (w *Watcher) runOnce(ctx context.Context) (time.Time, error) {
	loadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	models, err := w.Load(loadCtx)
	cancel()
	if err != nil {
		return time.Time{}, err
	}
	now := time.Now()
	if w.Now != nil {
		now = w.Now()
	}
	findings := w.Catalog.Check(models, now, w.Horizon)

	mismatch := map[string]bool{}
	warnings := 0
	for _, f := range findings {
		if f.Kind == KindPriceMismatch {
			if w.apply(ctx, f) {
				continue
			}
			mismatch[f.Model] = true
		}
		if f.Severity == SeverityInfo {
			log.Debug().Str("model", f.Model).Str("kind", string(f.Kind)).Msg(f.Message)
			continue
		}
		warnings++
		log.Warn().Str("model", f.Model).Str("vendor", f.Vendor).Str("kind", string(f.Kind)).
			Str("replacement", f.Replacement).Msg("model catalog: " + f.Message)
	}
	checked := Checked(w.Catalog, models)
	w.export(checked, now, mismatch)
	log.Info().Int("models", len(checked)).Int("findings", len(findings)).Int("warnings", warnings).
		Str("catalog", w.Catalog.Verified).Msg("model catalog check done")
	return w.nextChange(checked, now), nil
}

func (w *Watcher) nextChange(models []*proxydb.Model, now time.Time) time.Time {
	var next time.Time
	consider := func(t time.Time) {
		if t.After(now) && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	for _, m := range models {
		e, ok := w.Catalog.Lookup(m.Vendor, m.ID)
		if !ok {
			continue
		}
		if p, ok := w.Catalog.NextPriceChange(e, now); ok {
			consider(p.FromTime())
		}
		if at, ok := e.ShutdownAt(); ok {
			consider(at)
		}
	}
	return next
}

func (w *Watcher) apply(ctx context.Context, f Finding) bool {
	if w.Apply == nil {
		return false
	}
	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := w.Apply(applyCtx, f.Model, PriceUpdate(f.Prices)); err != nil {
		log.Warn().Err(err).Str("model", f.Model).Msg("applying catalog prices failed")
		return false
	}
	observability.ModelPricesAppliedTotal.WithLabelValues(f.Model).Inc()
	log.Info().Str("model", f.Model).Str("vendor", f.Vendor).Str("prices", formatDiffs(f.Prices)).
		Str("catalog", w.Catalog.Verified).Msg("model prices updated to the vendor's list")
	return true
}

// export sets the new series before deleting the ones that went away, so a
// scrape never sees the gauges empty.
func (w *Watcher) export(models []*proxydb.Model, now time.Time, mismatch map[string]bool) {
	lifecycle, shutdown, price := map[[3]string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range models {
		e, ok := w.Catalog.Lookup(m.Vendor, m.ID)
		if !ok {
			continue
		}
		l := [3]string{m.ID, m.Vendor, string(e.StatusAt(now))}
		lifecycle[l] = true
		observability.ModelLifecycle.WithLabelValues(l[:]...).Set(1)
		if at, ok := e.ShutdownAt(); ok {
			shutdown[m.ID] = true
			observability.ModelShutdownTimestamp.WithLabelValues(m.ID).Set(float64(at.Unix()))
		}
		price[m.ID] = true
		v := 0.0
		if mismatch[m.ID] {
			v = 1
		}
		observability.ModelPriceMismatch.WithLabelValues(m.ID).Set(v)
	}
	for l := range w.lifecycle {
		if !lifecycle[l] {
			observability.ModelLifecycle.DeleteLabelValues(l[:]...)
		}
	}
	for id := range w.shutdown {
		if !shutdown[id] {
			observability.ModelShutdownTimestamp.DeleteLabelValues(id)
		}
	}
	for id := range w.price {
		if !price[id] {
			observability.ModelPriceMismatch.DeleteLabelValues(id)
		}
	}
	w.lifecycle, w.shutdown, w.price = lifecycle, shutdown, price
}
