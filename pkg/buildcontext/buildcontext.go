/*
Copyright 2018 Google LLC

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

package buildcontext

import (
	"errors"
	"strings"

	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/constants"
	"github.com/suhdev/kaniko/pkg/util"
)

const (
	TarBuildContextPrefix = "tar://"
	OCIBuildContextPrefix = "oci://"
)

type BuildOptions struct {
	GitBranch            string
	GitSingleBranch      bool
	GitRecurseSubmodules bool
	InsecureSkipTLS      bool
	// GitDepth makes a shallow clone (and shallow submodules) when > 0.
	GitDepth int
	// GitSSHKey, GitKnownHosts and GitTokenFile are credentials for git
	// contexts; the GIT_* environment variables are used when unset.
	GitSSHKey     string
	GitKnownHosts string
	GitTokenFile  string

	// S3Endpoint, S3Region and S3ForcePathStyle configure s3:// contexts
	// for S3-compatible stores such as MinIO, Ceph or R2.
	S3Endpoint       string
	S3Region         string
	S3ForcePathStyle bool

	// RegistryOptions and Platform are used to pull oci:// contexts.
	RegistryOptions config.RegistryOptions
	Platform        string
}

// BuildContext unifies calls to download and unpack the build context.
type BuildContext interface {
	// Unpacks a build context and returns the directory where it resides
	UnpackTarFromBuildContext() (string, error)
}

// GetBuildContext parses srcContext for the prefix and returns related buildcontext
// parser
func GetBuildContext(srcContext string, opts BuildOptions) (BuildContext, error) {
	split := strings.SplitAfter(srcContext, "://")
	if len(split) > 1 {
		prefix := split[0]
		context := split[1]

		switch prefix {
		case constants.GCSBuildContextPrefix:
			return &GCS{context: srcContext}, nil
		case constants.S3BuildContextPrefix:
			return &S3{context: srcContext, opts: opts}, nil
		case constants.LocalDirBuildContextPrefix:
			return &Dir{context: context}, nil
		case constants.GitBuildContextPrefix:
			return &Git{context: context, opts: opts}, nil
		case constants.HTTPSBuildContextPrefix:
			if util.ValidAzureBlobStorageHost(srcContext) {
				return &AzureBlob{context: srcContext}, nil
			}
			return &HTTPSTar{context: srcContext}, nil
		case TarBuildContextPrefix:
			return &Tar{context: context}, nil
		case OCIBuildContextPrefix:
			return &OCI{context: context, opts: opts}, nil
		}
	}
	return nil, errors.New("unknown build context prefix provided, please use one of the following: gs://, dir://, tar://, s3://, git://, https://, oci://")
}
