// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

//go:build !js

package cmd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/session/filesync"
	"github.com/moby/buildkit/util/progress/progressui"
	"github.com/tonistiigi/fsutil"
	buildapi "unikraft.com/cloud/sdk/build"
	"unikraft.com/x/build"
	"unikraft.com/x/build/buildflags"
	"unikraft.com/x/build/progress"
	"unikraft.com/x/image-spec/reference"
	"unikraft.com/x/image-spec/schemes"
	"unikraft.com/x/kraftfile"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/pkg/model"
)

// remoteContext is the name the session serves the build context under.
const remoteContext = "context"

// runRemote builds on the build service, which pushes the image.
func (c *ImageBuildCmd) runRemote(ctx context.Context, cfg *config.Config, partition *model.Partition) error {
	client, req, s, err := c.prepareRemote(ctx, cfg, nil)
	if err != nil {
		return err
	}
	defer s.Close()

	b, err := client.CreateBuild(ctx, req)
	if err != nil {
		return err
	}
	log.G(ctx).Info().Str("id", b.ID).Msg("created build")

	if err := followRemote(ctx, client, b, s, os.Stderr); err != nil {
		return err
	}

	if partition != nil {
		if err := addImageToPartition(ctx, partition, *req.Output[0].Image); err != nil {
			return fmt.Errorf("adding built image to partition: %w", err)
		}
	}
	return nil
}

func (c *ImageBuildCmd) prepareRemote(ctx context.Context, cfg *config.Config, src *buildapi.Source) (*buildapi.Client, buildapi.CreateBuildRequest, *session.Session, error) {
	profile, err := cfg.CurrentProfile()
	if err != nil {
		return nil, buildapi.CreateBuildRequest{}, nil, err
	}
	url := cmp.Or(os.Getenv("UNIKRAFT_BUILD_URL"), profile.BuildURL, buildapi.DefaultServer)
	// The service gets the profile's token, the project and its secrets.
	if err := checkBuildURL(url); err != nil {
		return nil, buildapi.CreateBuildRequest{}, nil, err
	}

	secrets, err := buildflags.ParseSecretSpecs(c.Secret)
	if err != nil {
		return nil, buildapi.CreateBuildRequest{}, nil, err
	}
	ssh, err := buildflags.ParseSSHSpecs(c.SSH)
	if err != nil {
		return nil, buildapi.CreateBuildRequest{}, nil, err
	}
	req, dir, err := c.remoteRequest(ctx, src, secrets, ssh)
	if err != nil {
		return nil, buildapi.CreateBuildRequest{}, nil, err
	}

	client, err := builderClient(cfg, url)
	if err != nil {
		return nil, buildapi.CreateBuildRequest{}, nil, err
	}
	log.G(ctx).Info().Str("url", url).Msg("building remotely")

	if src != nil {
		return client, req, nil, nil
	}
	s, err := remoteSession(ctx, dir, secrets, ssh)
	return client, req, s, err
}

// followRemote attaches s to the build b and draws its progress on w until it ends.
func followRemote(ctx context.Context, client *buildapi.Client, b *buildapi.Build, s *session.Session, w io.Writer) (err error) {
	// A live display draws over a line logged after it starts.
	disp, err := progress.NewDisplay(ctx, w, progressui.AutoMode)
	if err != nil {
		cancelRemote(ctx, client, b.ID)
		return err
	}
	cancel := false
	defer func() {
		if cerr := disp.Close(); err == nil {
			err = cerr
		}
		if cancel {
			cancelRemote(ctx, client, b.ID)
		}
	}()

	if b.Session != nil {
		if err := client.Attach(ctx, b.ID, s); err != nil {
			cancel = true
			return err
		}
	}

	for ev, err := range client.Logs(ctx, b.ID) {
		if err != nil {
			cancel = true
			return err
		}
		if ev.SolveStatus != nil {
			disp.Write(ev.SolveStatus)
		}
		if ev.Error != nil {
			return ev.Error
		}
		if ev.Result != nil {
			for _, img := range ev.Result.Images {
				log.G(ctx).Info().Str("output", img.Ref).Str("digest", img.Digest).Msg("pushed image")
			}
		}
	}
	return nil
}

// cancelRemote cancels the remote build id, also once ctx has ended, waiting at most 10 seconds.
func cancelRemote(ctx context.Context, client *buildapi.Client, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := client.CancelBuild(ctx, id); err != nil {
		log.G(ctx).Warn().Err(err).Str("id", id).Msg("could not cancel build, it may still run")
		return
	}
	log.G(ctx).Info().Str("id", id).Msg("cancelled build")
}

// remoteRequest returns the request for a remote build of c, and the directory its session serves.
func (c *ImageBuildCmd) remoteRequest(ctx context.Context, src *buildapi.Source, secrets []*buildflags.Secret, ssh []*buildflags.SSH) (buildapi.CreateBuildRequest, string, error) {
	if c.Insecure != nil {
		return buildapi.CreateBuildRequest{}, "", errors.New("--insecure does not apply to a remote build")
	}
	if c.Output == "" {
		return buildapi.CreateBuildRequest{}, "", errors.New("a remote build needs --output, the image to push")
	}
	output, err := imageLocation(ctx, c.Output)
	if err != nil {
		return buildapi.CreateBuildRequest{}, "", err
	}
	if output.Scheme != schemes.OCI {
		return buildapi.CreateBuildRequest{}, "", fmt.Errorf("a remote build pushes to a registry, not to %s", output)
	}
	ref, err := reference.Parse(output.Path, reference.WithDefaultDomain("index.unikraft.io"))
	if err != nil {
		return buildapi.CreateBuildRequest{}, "", err
	}

	req := buildapi.CreateBuildRequest{
		Platforms: c.Arch,
		NoCache:   new(c.NoCache),
		Output:    []buildapi.BuildOutput{buildapi.Image(ref.String())},
	}
	if len(c.Metro) > 0 {
		req.Hints = &buildapi.BuildHints{Metros: c.Metro}
	}
	if c.Builder != "" && c.Builder != "remote" {
		req.Builder = &buildapi.Builder{Name: &c.Builder}
	}

	dir := ""
	if src != nil {
		req.Contexts.Context = *src
		req.Kraftfile = buildapi.KraftfileFrom(*src)
	} else {
		fi, err := os.Stat(c.Input)
		if errors.Is(err, fs.ErrNotExist) {
			return buildapi.CreateBuildRequest{}, "", fmt.Errorf("build input %q does not exist", c.Input)
		}
		if err != nil {
			return buildapi.CreateBuildRequest{}, "", err
		}
		name := ""
		dir = c.Input
		if fi.IsDir() {
			for _, n := range kraftfile.DefaultFileNames {
				if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
					name = n
					break
				}
			}
		} else {
			dir, name = filepath.Dir(c.Input), filepath.Base(c.Input)
		}

		served := buildapi.SessionSource(remoteContext)
		req.Contexts.Context = served
		req.Registries = map[string]buildapi.Registry{"*": buildapi.SessionRegistry()}
		switch {
		case name == "": // a directory without a Kraftfile builds its Dockerfile
		case build.IsDockerfile(name):
			req.Contexts.Dockerfile = new(served.WithFilename(name))
		default:
			req.Kraftfile = buildapi.KraftfileFrom(served.WithFilename(name))
		}
	}

	for _, arg := range c.BuildArg {
		key, val, ok := strings.Cut(arg, "=")
		if key == "" {
			return buildapi.CreateBuildRequest{}, "", fmt.Errorf("invalid build-arg %q", arg)
		}
		if !ok {
			if val, ok = os.LookupEnv(key); !ok {
				continue
			}
		}
		if req.BuildArgs == nil {
			req.BuildArgs = map[string]string{}
		}
		req.BuildArgs[key] = val
	}

	for _, secret := range secrets {
		if req.Secrets == nil {
			req.Secrets = map[string]buildapi.Secret{}
		}
		req.Secrets[secret.ID] = buildapi.SessionSecret(secret.ID)
	}

	for _, agent := range ssh {
		if req.SSH == nil {
			req.SSH = map[string]buildapi.SSHAgent{}
		}
		req.SSH[agent.ID] = buildapi.SSHAgent{Session: agent.ID}
	}

	return req, dir, nil
}

// remoteSession serves dir, the registry logins, secrets and ssh to a remote build.
func remoteSession(ctx context.Context, dir string, secrets []*buildflags.Secret, ssh []*buildflags.SSH) (*session.Session, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// The key keeps filesync incremental across builds of dir without sending its path.
	sum := sha256.Sum256([]byte(abs))
	s, err := session.NewSession(ctx, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, err
	}

	fs, err := fsutil.NewFS(abs)
	if err != nil {
		return nil, err
	}
	s.Allow(filesync.NewFSSyncProvider(filesync.StaticDirSource{remoteContext: fs}))

	auth, err := authAttachable(ctx)
	if err != nil {
		return nil, err
	}
	s.Allow(auth)

	if len(secrets) > 0 {
		a, err := buildflags.CreateSecrets(secrets)
		if err != nil {
			return nil, err
		}
		s.Allow(a)
	}
	if len(ssh) > 0 {
		a, err := buildflags.CreateSSH(ssh)
		if err != nil {
			return nil, err
		}
		s.Allow(a)
	}

	return s, nil
}
