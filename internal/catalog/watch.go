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
}

// Run checks at once and then every Interval until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("model catalog check failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce loads the models, applies price updates if enabled and refreshes
// the metrics.
func (w *Watcher) RunOnce(ctx context.Context) error {
	loadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	models, err := w.Load(loadCtx)
	cancel()
	if err != nil {
		return err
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
	w.export(models, now, mismatch)
	log.Info().Int("models", len(models)).Int("findings", len(findings)).Int("warnings", warnings).
		Str("catalog", w.Catalog.Verified).Msg("model catalog check done")
	return nil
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

func (w *Watcher) export(models []*proxydb.Model, now time.Time, mismatch map[string]bool) {
	observability.ModelLifecycle.Reset()
	observability.ModelShutdownTimestamp.Reset()
	observability.ModelPriceMismatch.Reset()
	for _, m := range models {
		e, ok := w.Catalog.Lookup(m.Vendor, m.ID)
		if !ok {
			continue
		}
		observability.ModelLifecycle.WithLabelValues(m.ID, m.Vendor, string(e.StatusAt(now))).Set(1)
		if at, ok := e.ShutdownAt(); ok {
			observability.ModelShutdownTimestamp.WithLabelValues(m.ID).Set(float64(at.Unix()))
		}
		v := 0.0
		if mismatch[m.ID] {
			v = 1
		}
		observability.ModelPriceMismatch.WithLabelValues(m.ID).Set(v)
	}
}
