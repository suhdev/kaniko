/*
Copyright 2026 Google LLC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/suhdev/kaniko/pkg/cache"
	"github.com/suhdev/kaniko/pkg/logging"
)

var (
	pruneDryRun    bool
	pruneCacheRepo string
)

func init() {
	pruneCmd.Flags().BoolVar(&pruneDryRun, "dry-run", false, "Only list what would be removed.")
	pruneCmd.Flags().StringVar(&pruneCacheRepo, "cache-repo", "", "Also prune an OCI layout layer cache, given as oci:<path> like the executor's --cache-repo.")
	RootCmd.AddCommand(pruneCmd)
}

var pruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Remove cache entries older than --cache-ttl",
	Long: `Remove the base images in --cache-dir that are older than --cache-ttl,
with their manifests and any downloads an interrupted warmer left behind.
With --cache-repo oci:<path>, also remove the expired entries of that OCI
layout layer cache. Directories in --cache-dir, such as the RUN --mount=type=cache
caches under "mounts", are left alone. A --cache-ttl of 0 keeps every entry.`,
	Args: cobra.NoArgs,
	// Prune needs none of the image options that warming checks.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		return logging.Configure(logLevel, logFormat, logTimestamp)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if opts.CacheDir == "" && pruneCacheRepo == "" {
			return errors.New("nothing to prune: set --cache-dir or --cache-repo")
		}
		if pruneCacheRepo != "" && !strings.HasPrefix(pruneCacheRepo, "oci:") {
			return fmt.Errorf("--cache-repo %q: only oci:<path> layer caches can be pruned; expire registry caches with the registry's retention policy", pruneCacheRepo)
		}
		now := time.Now()
		var total cache.PruneResult
		if opts.CacheDir != "" {
			res, err := cache.PruneCacheDir(opts.CacheDir, opts.CacheTTL, now, pruneDryRun)
			if err != nil {
				return fmt.Errorf("pruning %s: %w", opts.CacheDir, err)
			}
			total.Removed = append(total.Removed, res.Removed...)
			total.Bytes += res.Bytes
		}
		if pruneCacheRepo != "" {
			res, err := cache.PruneLayoutCache(pruneCacheRepo, opts.CacheTTL, now, pruneDryRun)
			if err != nil {
				return fmt.Errorf("pruning %s: %w", pruneCacheRepo, err)
			}
			total.Removed = append(total.Removed, res.Removed...)
			total.Bytes += res.Bytes
		}
		verb := "Removed"
		if pruneDryRun {
			verb = "Would remove"
			for _, p := range total.Removed {
				fmt.Fprintln(cmd.OutOrStdout(), p)
			}
		}
		logrus.Infof("%s %d cache entries (%d bytes)", verb, len(total.Removed), total.Bytes)
		return nil
	},
}
