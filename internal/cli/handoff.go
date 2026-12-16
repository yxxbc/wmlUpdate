package cli

import (
	"encoding/json"

	"github.com/spf13/cobra"
)

func (a *app) handoffCmd() *cobra.Command {
	var installed string
	cmd := &cobra.Command{
		Use: "handoff", Short: "Export portable installation identity as JSON for another updater",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if installed == "" {
				return usageError("handoff requires --current-version confirmed by the host")
			}
			if a.osName != "" || a.archName != "" || a.channel != "" || a.prerelease {
				return usageError("handoff does not accept platform or channel overrides")
			}
			cfg, p, err := a.prepared()
			if err != nil {
				return err
			}
			eng, err := a.newEngine(cfg, p)
			if err != nil {
				return err
			}
			defer eng.Close()
			snapshot, err := eng.ExportHandoff(cmd.Context(), installed)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(snapshot)
		},
	}
	cmd.Flags().StringVar(&installed, "current-version", "", "confirmed installed application version (required)")
	return cmd
}
