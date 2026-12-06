package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/yxxbc/wmlUpdate/internal/checksum"
	"github.com/yxxbc/wmlUpdate/internal/delta"
	"github.com/yxxbc/wmlUpdate/internal/deltaindex"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

func (a *app) deltaCmd() *cobra.Command {
	var base, target, output, from, assetURL string
	cmd := &cobra.Command{
		Use: "delta", Short: "Build an optional updater delta and print its index entry",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if _, err := version.Parse(from); err != nil {
				return usageError("--from must be the base artifact's SemVer")
			}
			baseFile, err := os.Open(base)
			if err != nil {
				return err
			}
			defer baseFile.Close()
			targetFile, err := os.Open(target)
			if err != nil {
				return err
			}
			defer targetFile.Close()
			bf, err := baseFile.Stat()
			if err != nil {
				return err
			}
			tf, err := targetFile.Stat()
			if err != nil {
				return err
			}
			if !bf.Mode().IsRegular() || !tf.Mode().IsRegular() {
				return errors.New("base and target must be regular artifact files")
			}
			if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
				return errors.New("delta output already exists or cannot be created")
			}
			tmp, err := os.CreateTemp(filepath.Dir(output), ".wml-delta-")
			if err != nil {
				return err
			}
			defer os.Remove(tmp.Name())
			buildErr := delta.Build(c.Context(), baseFile, targetFile, bf.Size(), tf.Size(), tmp)
			if err := errors.Join(buildErr, tmp.Close()); err != nil {
				return err
			}
			patchHash, size, err := checksum.File(tmp.Name())
			if err != nil {
				return err
			}
			if size >= tf.Size()-tf.Size()/4 {
				_, err := c.OutOrStdout().Write([]byte("null\n"))
				return err
			}
			baseHash, _, err := checksum.File(base)
			if err != nil {
				return err
			}
			targetHash, _, err := checksum.File(target)
			if err != nil {
				return err
			}
			entry := deltaindex.Entry{From: from, BaseName: filepath.Base(base), BaseSHA256: baseHash,
				TargetSHA256: targetHash, URL: assetURL, SHA256: patchHash, Size: size, Format: delta.Format}
			if !entry.Valid() {
				return usageError("invalid base name or --url")
			}
			if err := os.Rename(tmp.Name(), output); err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(entry)
		},
	}
	cmd.Flags().StringVar(&base, "base", "", "immutable base artifact")
	cmd.Flags().StringVar(&target, "target", "", "immutable target artifact")
	cmd.Flags().StringVar(&output, "out", "", "new patch file")
	cmd.Flags().StringVar(&from, "from", "", "base artifact version")
	cmd.Flags().StringVar(&assetURL, "url", "", "published patch URL, relative or absolute")
	for _, name := range []string{"base", "target", "out", "from", "url"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}
