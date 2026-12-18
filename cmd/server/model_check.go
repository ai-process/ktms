package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/ai-process/ktms/internal/catalog"
	"github.com/ai-process/ktms/internal/config"
	"github.com/ai-process/ktms/internal/proxydb"
)

// startModelCheck runs the catalog check in the background on every replica.
// Replicas of one version write the same prices; during a rolling upgrade the
// two catalogs may each write theirs until the old replicas are gone.
func startModelCheck(ctx context.Context, cfg *config.Config, db *proxydb.DB, refresh func()) {
	if cfg.ModelCheckInterval <= 0 {
		return
	}
	w := &catalog.Watcher{
		Catalog:  catalog.Default(),
		Load:     db.LoadModels,
		Interval: cfg.ModelCheckInterval,
		Horizon:  time.Duration(cfg.ModelShutdownWarnDays) * 24 * time.Hour,
	}
	if cfg.ModelPricesAutoApply {
		w.Apply = func(ctx context.Context, id string, p proxydb.ModelPrices) error {
			_, err := db.Mutate(ctx, func(tx pgx.Tx) error {
				found, err := proxydb.SetModelPrices(ctx, tx, id, p)
				if err == nil && !found {
					err = fmt.Errorf("model %s no longer exists", id)
				}
				return err
			}, nil)
			if err == nil {
				refresh()
			}
			return err
		}
	}
	log.Info().Str("catalog", catalog.Default().Verified).Dur("interval", cfg.ModelCheckInterval).
		Bool("auto_apply_prices", cfg.ModelPricesAutoApply).Msg("model catalog check enabled")
	go w.Run(ctx)
}
