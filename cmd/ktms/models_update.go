package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/ai-process/ktms/internal/catalog"
	"github.com/ai-process/ktms/internal/declarative"
)

func (a *app) modelsUpdateCmd() *cobra.Command {
	var (
		days            int
		newer, yes, dry bool
	)
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Replace shut down models and fix prices from the vendor catalog",
		Long: "Plans what ktms models check asks for, as ktms config apply would: a model that is shut\n" +
			"down, shuts down within --days or is redirected gives way to its replacement in rules,\n" +
			"team and key allowlists and is disabled; prices follow the vendor's list. --newer also\n" +
			"moves models to the vendor's newer one. Embedding models are never replaced: the new\n" +
			"model's vectors need a re-embedding. Nothing changes before you confirm the plan.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			c, closeConn, err := a.t.admin()
			if err != nil {
				return err
			}
			defer closeConn()
			ctx, cancel := a.ctx()
			defer cancel()
			live, err := declarative.Fetch(ctx, c)
			if err != nil {
				return err
			}
			u, err := declarative.UpdateFromCatalog(live, catalog.Default(), declarative.CatalogOptions{
				Now: time.Now(), Horizon: time.Duration(days) * 24 * time.Hour, Newer: newer})
			if err != nil {
				return err
			}
			for _, r := range u.Replacements {
				how := "already configured"
				if r.Created {
					how = "added with the settings of " + r.Old
				}
				fmt.Fprintf(a.stdout, "%s → %s (%s): %s\n", r.Old, r.New, how, r.Reason)
			}
			for _, id := range u.Prices {
				fmt.Fprintf(a.stdout, "%s: prices from the vendor's list\n", id)
			}
			for _, n := range u.Notes {
				fmt.Fprintf(a.stdout, "! %s\n", n)
			}
			plan, err := declarative.Build(u.Config, live, declarative.Options{})
			if err != nil {
				return err
			}
			if len(u.Replacements)+len(u.Prices)+len(u.Notes) > 0 {
				fmt.Fprintln(a.stdout)
			}
			plan.Write(a.stdout)
			if dry || plan.Empty() {
				return nil
			}
			if err := a.applyPlan(c, live, plan, yes); err != nil {
				return err
			}
			fmt.Fprintln(a.stdout, "If you keep the configuration in a file, bring it up to date with ktms config export.")
			return nil
		},
	}
	cmd.Flags().IntVar(&days, "days", 90, "replace models that shut down within this many days")
	cmd.Flags().BoolVar(&newer, "newer", false, "also move models to the vendor's newer one")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "show the plan, change nothing")
	cmd.Flags().BoolVar(&yes, "yes", false, "apply without asking")
	return cmd
}
