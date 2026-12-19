package main

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/catalog"
	"github.com/ai-process/ktms/internal/proxydb"
)

func (a *app) modelsCheckCmd() *cobra.Command {
	var (
		format string
		days   int
		strict bool
	)
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check models against the vendors' lifecycle and list prices",
		Long: "Compares the configured models with the vendor catalog built into this ktms: shut down,\n" +
			"redirected or soon retired models, prices that differ from the vendor's list, upcoming\n" +
			"price changes and newer models. --strict exits non-zero on errors and warnings.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			p, err := newPrinter(a.stdout, format)
			if err != nil {
				return err
			}
			return a.call(func(ctx context.Context, c pb.AdminServiceClient) error {
				cfg, err := c.GetConfig(ctx, &pb.GetConfigRequest{})
				if err != nil {
					return err
				}
				cat := catalog.Default()
				findings := cat.Check(modelsForCheck(cfg.GetModels()), time.Now(), time.Duration(days)*24*time.Hour)
				if !p.table() {
					if findings == nil {
						findings = []catalog.Finding{}
					}
					if err := p.data(findings); err != nil {
						return err
					}
				} else if len(findings) == 0 {
					_, err := fmt.Fprintf(a.stdout, "All models match the vendor catalog of %s.\n", cat.Verified)
					return err
				} else {
					rows := make([][]string, len(findings))
					for i, f := range findings {
						rows[i] = []string{string(f.Severity), f.Model, string(f.Kind), f.Message}
					}
					if err := p.rows([]string{"SEVERITY", "MODEL", "FINDING", "DETAIL"}, rows); err != nil {
						return err
					}
				}
				if strict {
					n := 0
					for _, f := range findings {
						if f.Severity != catalog.SeverityInfo {
							n++
						}
					}
					if n > 0 {
						return fmt.Errorf("%d model findings need action", n)
					}
				}
				return nil
			})
		},
	}
	outputFlag(cmd, &format)
	cmd.Flags().IntVar(&days, "days", 90, "warn about shutdowns and price changes this many days ahead")
	cmd.Flags().BoolVar(&strict, "strict", false, "exit non-zero when a finding is an error or a warning")
	return cmd
}

// modelsForCheck keeps what the check reads: the price defaults live on proxydb.Model.
func modelsForCheck(ms []*pb.ModelSpec) []*proxydb.Model {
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
