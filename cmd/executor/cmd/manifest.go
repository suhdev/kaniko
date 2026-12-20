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

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/executor"
	"github.com/suhdev/kaniko/pkg/logging"
)

var manifestDigestFiles []string

func init() {
	manifestCmd.Flags().StringArrayVar(&manifestDigestFiles, "from-digest-file", nil,
		"File written by --digest-file or --image-name-with-digest-file of an earlier build. A bare digest is looked up in the repository of the first --destination. Set it repeatedly for multiple images.")
	RootCmd.AddCommand(manifestCmd)
}

var manifestCmd = &cobra.Command{
	Use:   "manifest [flags] [IMAGE...]",
	Short: "Push a multi-platform image index made of images built earlier",
	Long: `Push a multi-platform image index (manifest list) made of images that
earlier kaniko runs built and pushed, one per platform, for example in
parallel CI jobs. Name the images as arguments (repo:tag or repo@digest) or
with --from-digest-file; an image that is itself an index adds each of its
images. The platform of each image is read from its config.

The index is pushed to every --destination. --digest-file,
--image-name-with-digest-file, --oci-layout-path, --annotation (index and
manifest-descriptor types) and the registry flags work as for a build.

Example:
  executor manifest --destination registry.example.com/app:1.0 \
    --from-digest-file amd64.digest --from-digest-file arm64.digest`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := logging.Configure(logLevel, logFormat, logTimestamp); err != nil {
			return err
		}
		cmd.SilenceUsage = true
		return pushManifest(args, manifestDigestFiles, opts)
	},
}

func pushManifest(refs, digestFiles []string, opts *config.KanikoOptions) error {
	if !opts.NoPush && len(opts.Destinations) == 0 {
		return errors.New("you must provide --destination, or use --no-push")
	}
	if opts.TarPath != "" {
		return errors.New("--tar-path cannot hold an image index; use --oci-layout-path")
	}
	anns, err := executor.ParseAnnotations(opts.Annotations)
	if err != nil {
		return err
	}
	var descAnns []executor.Annotation
	var indexAnns []executor.Annotation
	for _, a := range anns {
		for _, t := range a.Types {
			switch t {
			case executor.AnnotationIndex:
				indexAnns = append(indexAnns, a)
			case executor.AnnotationManifestDescriptor:
				descAnns = append(descAnns, a)
			default:
				return fmt.Errorf("annotation %s: executor manifest cannot change the manifests of existing images; use the index or manifest-descriptor type", a.Key)
			}
		}
	}

	var defaultRepo name.Repository
	if len(opts.Destinations) > 0 {
		ref, err := name.NewTag(opts.Destinations[0], name.WeakValidation)
		if err != nil {
			return fmt.Errorf("parsing --destination: %w", err)
		}
		defaultRepo = ref.Context()
	}
	images, err := executor.ManifestSources(refs, digestFiles, defaultRepo, &opts.RegistryOptions)
	if err != nil {
		return err
	}
	var platforms []string
	for i := range images {
		p := images[i].Platform.String()
		platforms = append(platforms, p)
		extra := executor.AnnotationsFor(descAnns, executor.AnnotationManifestDescriptor, p)
		if len(extra) > 0 {
			if images[i].Annotations == nil {
				images[i].Annotations = map[string]string{}
			}
			for k, v := range extra {
				images[i].Annotations[k] = v
			}
		}
	}
	idx, err := executor.NewIndex(images, executor.AnnotationsFor(indexAnns, executor.AnnotationIndex, ""))
	if err != nil {
		return err
	}
	d, err := idx.Digest()
	if err != nil {
		return err
	}
	logrus.Infof("Image index %s holds %s", d, strings.Join(platforms, ", "))
	return executor.DoPushIndex(idx, opts)
}
