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
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/constants"
	"github.com/suhdev/kaniko/pkg/util"
	"github.com/suhdev/kaniko/pkg/util/bucket"
)

// S3 unifies calls to download and unpack the build context.
type S3 struct {
	context string
	opts    BuildOptions
}

// s3Settings resolves the endpoint, region and addressing style from the
// flags, falling back to S3_ENDPOINT, S3_FORCE_PATH_STYLE and the AWS SDK's
// own configuration (AWS_REGION, profiles).
func (s *S3) s3Settings() (endpoint, region string, pathStyle bool) {
	endpoint = s.opts.S3Endpoint
	if endpoint == "" {
		endpoint = os.Getenv(constants.S3EndpointEnv)
	}
	pathStyle = s.opts.S3ForcePathStyle || strings.EqualFold(os.Getenv(constants.S3ForcePathStyle), "true")
	return endpoint, s.opts.S3Region, pathStyle
}

// UnpackTarFromBuildContext download and untar a file from s3
func (s *S3) UnpackTarFromBuildContext() (string, error) {
	bucket, item, err := bucket.GetNameAndFilepathFromURI(s.context)
	if err != nil {
		return "", fmt.Errorf("getting bucketname and filepath from context: %w", err)
	}

	endpoint, region, forcePath := s.s3Settings()

	var loadOpts []func(*config.LoadOptions) error
	if region != "" {
		loadOpts = append(loadOpts, config.WithRegion(region))
	}
	cfg, err := config.LoadDefaultConfig(context.TODO(), loadOpts...)
	if err != nil {
		return bucket, err
	}
	if cfg.Region == "" && endpoint != "" {
		// S3-compatible stores such as MinIO ignore the region, but the
		// SDK refuses to sign without one.
		cfg.Region = "us-east-1"
	}
	client := s3.NewFromConfig(cfg, func(options *s3.Options) {
		// A custom endpoint (e.g. MinIO) applies to S3 only, not to the
		// services used to obtain credentials.
		if endpoint != "" {
			options.BaseEndpoint = aws.String(endpoint)
		}
		options.UsePathStyle = forcePath
	})
	directory := kConfig.BuildContextDir
	tarPath := filepath.Join(directory, constants.ContextTar)
	if err := os.MkdirAll(directory, 0750); err != nil {
		return directory, err
	}
	file, err := os.Create(tarPath)
	if err != nil {
		return directory, err
	}
	defer file.Close()
	obj, err := client.GetObject(context.TODO(), &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(item),
	})
	if err != nil {
		return directory, err
	}
	defer obj.Body.Close()
	if _, err := io.Copy(file, obj.Body); err != nil {
		return directory, fmt.Errorf("downloading s3://%s/%s: %w", bucket, item, err)
	}
	if err := file.Close(); err != nil {
		return directory, err
	}

	return directory, util.UnpackCompressedTar(tarPath, directory)
}
