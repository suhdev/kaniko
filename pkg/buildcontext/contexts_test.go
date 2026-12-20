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

package buildcontext

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	kConfig "github.com/suhdev/kaniko/pkg/config"
)

// contextTarGz returns a gzipped tar of files.
func contextTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for n, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func withBuildContextDir(t *testing.T) string {
	t.Helper()
	old := kConfig.BuildContextDir
	kConfig.BuildContextDir = filepath.Join(t.TempDir(), "buildcontext") + "/"
	t.Cleanup(func() { kConfig.BuildContextDir = old })
	return kConfig.BuildContextDir
}

func checkFile(t *testing.T, dir, name, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(b) != want {
		t.Errorf("%s: got %q (%v), want %q", name, b, err, want)
	}
}

// TestS3ContextCustomEndpoint serves the context from a fake path-style S3
// endpoint and checks that the endpoint, region and addressing flags are
// used.
func TestS3ContextCustomEndpoint(t *testing.T) {
	archive := contextTarGz(t, map[string]string{"Dockerfile": "FROM scratch\n"})
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		if r.URL.Path != "/ctx-bucket/team/context.tar.gz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(archive)
	}))
	defer srv.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "minioadmin")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "minioadmin")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	dir := withBuildContextDir(t)
	bc, err := GetBuildContext("s3://ctx-bucket/team/context.tar.gz", BuildOptions{S3Endpoint: srv.URL, S3Region: "eu-west-3", S3ForcePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := bc.UnpackTarFromBuildContext()
	if err != nil {
		t.Fatalf("unpack: %v (request path %s)", err, gotPath)
	}
	if got != dir {
		t.Errorf("context dir %s, want %s", got, dir)
	}
	checkFile(t, dir, "Dockerfile", "FROM scratch\n")
	if !strings.Contains(gotAuth, "/eu-west-3/s3/") {
		t.Errorf("request not signed for eu-west-3: %q", gotAuth)
	}
}

// TestS3ContextS3CompatibleServer uploads a context to an in-process
// S3-compatible server (gofakes3, which speaks the S3 REST API the way MinIO
// does) with the AWS SDK and builds the context from it with the
// --s3-endpoint and --s3-force-path-style flags.
func TestS3ContextS3CompatibleServer(t *testing.T) {
	srv := httptest.NewServer(gofakes3.New(s3mem.New()).Server())
	defer srv.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "minioadmin")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "minioadmin")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "")

	ctx := context.Background()
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion("us-east-1"))
	if err != nil {
		t.Fatal(err)
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(srv.URL)
		o.UsePathStyle = true
	})
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("kaniko-ctx")}); err != nil {
		t.Fatal(err)
	}
	archive := contextTarGz(t, map[string]string{"Dockerfile": "FROM busybox\n", "app/main.sh": "echo hi\n"})
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("kaniko-ctx"), Key: aws.String("team/ctx.tar.gz"), Body: bytes.NewReader(archive)}); err != nil {
		t.Fatal(err)
	}

	dir := withBuildContextDir(t)
	bc, err := GetBuildContext("s3://kaniko-ctx/team/ctx.tar.gz", BuildOptions{S3Endpoint: srv.URL, S3ForcePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bc.UnpackTarFromBuildContext(); err != nil {
		t.Fatal(err)
	}
	checkFile(t, dir, "Dockerfile", "FROM busybox\n")
	checkFile(t, dir, "app/main.sh", "echo hi\n")

	// The environment fallbacks still work.
	t.Setenv("S3_ENDPOINT", srv.URL)
	t.Setenv("S3_FORCE_PATH_STYLE", "true")
	dir = withBuildContextDir(t)
	bc, err = GetBuildContext("s3://kaniko-ctx/team/ctx.tar.gz", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bc.UnpackTarFromBuildContext(); err != nil {
		t.Fatal(err)
	}
	checkFile(t, dir, "Dockerfile", "FROM busybox\n")
}

func ociRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func pushTo(t *testing.T, ref string, img v1.Image) {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
}

func unpackOCI(t *testing.T, ref string) (string, error) {
	t.Helper()
	withBuildContextDir(t)
	bc, err := GetBuildContext("oci://"+ref, BuildOptions{Platform: "linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	return bc.UnpackTarFromBuildContext()
}

// TestOCIContextImage: an image whose layer is the context, as
// `crane append -f context.tar.gz -t reg/ctx:1` makes.
func TestOCIContextImage(t *testing.T) {
	host := ociRegistry(t)
	archive := contextTarGz(t, map[string]string{"Dockerfile": "FROM scratch\n", "src/a.txt": "a\n"})
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(archive)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	pushTo(t, host+"/ctx:1", img)
	dir, err := unpackOCI(t, host+"/ctx:1")
	if err != nil {
		t.Fatal(err)
	}
	checkFile(t, dir, "Dockerfile", "FROM scratch\n")
	checkFile(t, dir, "src/a.txt", "a\n")
}

// TestOCIContextArtifact: an ORAS-style artifact with a context archive and
// a loose file.
func TestOCIContextArtifact(t *testing.T) {
	host := ociRegistry(t)
	archive := contextTarGz(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY extra.txt /\n"})
	art := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	art = mutate.ConfigMediaType(art, "application/vnd.oci.empty.v1+json")
	art, err := mutate.Append(art,
		mutate.Addendum{
			Layer:       static.NewLayer(archive, "application/vnd.oci.image.layer.v1.tar+gzip"),
			Annotations: map[string]string{ociTitleAnnotation: "context.tar.gz"},
		},
		mutate.Addendum{
			Layer:       static.NewLayer([]byte("extra\n"), "text/plain"),
			Annotations: map[string]string{ociTitleAnnotation: "extra.txt"},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	pushTo(t, host+"/ctx:artifact", art)
	dir, err := unpackOCI(t, host+"/ctx:artifact")
	if err != nil {
		t.Fatal(err)
	}
	checkFile(t, dir, "Dockerfile", "FROM scratch\nCOPY extra.txt /\n")
	checkFile(t, dir, "extra.txt", "extra\n")
}

func TestOCIContextRejectsEscapes(t *testing.T) {
	host := ociRegistry(t)
	evil := contextTarGz(t, map[string]string{"../../escape.txt": "x"})
	art, err := mutate.Append(mutate.MediaType(empty.Image, types.OCIManifestSchema1),
		mutate.Addendum{Layer: static.NewLayer(evil, types.OCILayer)})
	if err != nil {
		t.Fatal(err)
	}
	pushTo(t, host+"/evil:1", art)
	if _, err := unpackOCI(t, host+"/evil:1"); err == nil || !strings.Contains(err.Error(), "leaves the build context") {
		t.Fatalf("want an escape error, got %v", err)
	}

	art, err = mutate.Append(mutate.MediaType(empty.Image, types.OCIManifestSchema1),
		mutate.Addendum{Layer: static.NewLayer([]byte("x"), "text/plain"), Annotations: map[string]string{ociTitleAnnotation: "../x"}})
	if err != nil {
		t.Fatal(err)
	}
	pushTo(t, host+"/evil:2", art)
	if _, err := unpackOCI(t, host+"/evil:2"); err == nil {
		t.Fatal("want an error for a title outside the context")
	}

	if _, err := unpackOCI(t, host+"/missing:1"); err == nil {
		t.Fatal("want an error for a missing artifact")
	}
}
