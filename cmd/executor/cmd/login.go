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
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	dockercfg "github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/types"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/logging"
	"github.com/suhdev/kaniko/pkg/util"
)

// dockerHubAuthKey is the key Docker (and go-containerregistry's keychain)
// uses for Docker Hub credentials in config.json.
const dockerHubAuthKey = "https://index.docker.io/v1/"

type loginOptions struct {
	username      string
	password      string
	passwordStdin bool
	configDir     string
	verify        bool
}

var loginOpts loginOptions

func init() {
	loginCmd.Flags().StringVarP(&loginOpts.username, "username", "u", "", "Username")
	loginCmd.Flags().StringVarP(&loginOpts.password, "password", "p", "", "Password or token. Prefer --password-stdin, which keeps it out of the process list and shell history.")
	loginCmd.Flags().BoolVar(&loginOpts.passwordStdin, "password-stdin", false, "Read the password or token from stdin")
	loginCmd.Flags().StringVar(&loginOpts.configDir, "config-dir", "", "Directory of the Docker config.json to write. Defaults to $DOCKER_CONFIG (/kaniko/.docker in kaniko images), else ~/.docker.")
	loginCmd.Flags().BoolVar(&loginOpts.verify, "verify", true, "Check the credentials against the registry before saving them")
	logoutCmd.Flags().StringVar(&loginOpts.configDir, "config-dir", "", "Directory of the Docker config.json. Defaults to $DOCKER_CONFIG, else ~/.docker.")
	RootCmd.AddCommand(loginCmd, logoutCmd)
}

var loginCmd = &cobra.Command{
	Use:   "login [flags] REGISTRY",
	Short: "Save registry credentials to the Docker config.json that builds use",
	Long: `Save a username and password (or token) for a registry to the Docker
config.json that kaniko reads credentials from, like "docker login". Use it in
a CI step before the build when no credential helper fits, instead of writing
config.json by hand.

The credentials are checked against the registry first (--verify=false skips
that), using the registry flags such as --insecure-registry and
--registry-certificate.

Example:
  echo "$REGISTRY_TOKEN" | executor login -u ci --password-stdin registry.example.com`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := logging.Configure(logLevel, logFormat, logTimestamp); err != nil {
			return err
		}
		cmd.SilenceUsage = true
		if loginOpts.passwordStdin {
			if loginOpts.password != "" {
				return errors.New("--password and --password-stdin are mutually exclusive")
			}
			b, err := io.ReadAll(cmd.InOrStdin())
			if err != nil {
				return fmt.Errorf("reading password from stdin: %w", err)
			}
			loginOpts.password = strings.TrimRight(string(b), "\r\n")
		}
		return login(cmd.Context(), args[0], loginOpts, &opts.RegistryOptions, cmd.OutOrStdout())
	},
}

var logoutCmd = &cobra.Command{
	Use:   "logout [flags] REGISTRY",
	Short: "Remove registry credentials saved by login",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := logging.Configure(logLevel, logFormat, logTimestamp); err != nil {
			return err
		}
		cmd.SilenceUsage = true
		return logout(args[0], loginOpts.configDir, cmd.OutOrStdout())
	},
}

// authKey returns the config.json key for a registry argument, which may be
// a host, a URL or Docker Hub's names.
func authKey(server string) (string, name.Registry, error) {
	s := strings.TrimPrefix(strings.TrimPrefix(server, "https://"), "http://")
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, "/v1")
	s = strings.TrimSuffix(s, "/v2")
	if strings.Contains(s, "/") {
		return "", name.Registry{}, fmt.Errorf("%q is not a registry host: give the registry without a repository path", server)
	}
	reg, err := name.NewRegistry(s, name.WeakValidation)
	if err != nil {
		return "", name.Registry{}, fmt.Errorf("invalid registry %q: %w", server, err)
	}
	if reg.RegistryStr() == name.DefaultRegistry {
		return dockerHubAuthKey, reg, nil
	}
	return reg.RegistryStr(), reg, nil
}

func loadDockerConfig(dir string) (*configfile.ConfigFile, error) {
	if dir == "" {
		dir = dockercfg.Dir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", dir, err)
	}
	return dockercfg.Load(dir)
}

func login(ctx context.Context, server string, lo loginOptions, ro *config.RegistryOptions, out io.Writer) error {
	if lo.username == "" {
		return errors.New("--username is required")
	}
	if lo.password == "" {
		return errors.New("a password is required: use --password-stdin or --password")
	}
	key, reg, err := authKey(server)
	if err != nil {
		return err
	}
	if lo.verify {
		if err := verifyLogin(ctx, reg, authn.FromConfig(authn.AuthConfig{Username: lo.username, Password: lo.password}), ro); err != nil {
			return fmt.Errorf("logging in to %s: %w", reg.RegistryStr(), err)
		}
	}
	cf, err := loadDockerConfig(lo.configDir)
	if err != nil {
		return err
	}
	if helper := cf.CredentialHelpers[reg.RegistryStr()]; helper != "" {
		logrus.Warnf("config.json sets credential helper %q for %s; it takes precedence over the saved credentials", helper, reg.RegistryStr())
	} else if cf.CredentialsStore != "" {
		logrus.Warnf("config.json sets credsStore %q; it takes precedence over the saved credentials", cf.CredentialsStore)
	}
	cf.AuthConfigs[key] = types.AuthConfig{Username: lo.username, Password: lo.password, ServerAddress: key}
	if err := cf.Save(); err != nil {
		return fmt.Errorf("saving %s: %w", cf.Filename, err)
	}
	fmt.Fprintf(out, "Login succeeded: credentials for %s saved to %s\n", key, cf.Filename)
	return nil
}

func logout(server, configDir string, out io.Writer) error {
	key, _, err := authKey(server)
	if err != nil {
		return err
	}
	cf, err := loadDockerConfig(configDir)
	if err != nil {
		return err
	}
	if _, ok := cf.AuthConfigs[key]; !ok {
		fmt.Fprintf(out, "Not logged in to %s\n", key)
		return nil
	}
	delete(cf.AuthConfigs, key)
	if err := cf.Save(); err != nil {
		return fmt.Errorf("saving %s: %w", cf.Filename, err)
	}
	fmt.Fprintf(out, "Removed credentials for %s from %s\n", key, cf.Filename)
	return nil
}

// verifyLogin authenticates to the registry's /v2/ endpoint the way
// "docker login" does: a token exchange for registries with bearer auth,
// basic auth otherwise.
func verifyLogin(ctx context.Context, reg name.Registry, auth authn.Authenticator, ro *config.RegistryOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	host := reg.RegistryStr()
	if ro.Insecure || ro.InsecurePull || ro.InsecureRegistries.Contains(host) {
		r, err := name.NewRegistry(host, name.WeakValidation, name.Insecure)
		if err != nil {
			return err
		}
		reg = r
	}
	base, err := util.MakeTransport(*ro, host)
	if err != nil {
		return err
	}
	tr, err := transport.NewWithContext(ctx, reg, auth, base, nil)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s://%s/v2/", reg.Scheme(), host), nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return transport.CheckError(resp, http.StatusOK)
}
