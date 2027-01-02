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
	imagespec "unikraft.com/x/image-spec"
	"unikraft.com/x/image-spec/reference"
	"unikraft.com/x/image-spec/schemes"
	"unikraft.com/x/kraftfile"
	"unikraft.com/x/log"

	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
)

// remoteContext is the name the session serves the build context under.
const remoteContext = "context"

// runRemote builds on the build service, which pushes the image.
func (c *ImageBuildCmd) runRemote(ctx context.Context, cfg *config.Config, partition *model.Partition) error {
	if err := c.checkRemoteBuildContext(); err != nil {
		return err
	}
	profile, err := cfg.CurrentProfile()
	if err != nil {
		return err
	}
	url := cmp.Or(os.Getenv("UNIKRAFT_BUILD_URL"), profile.BuildURL, buildapi.DefaultServer)
	// The service gets the profile's token, the project and its secrets.
	if err := checkBuildURL(url); err != nil {
		return err
	}

	secrets, err := buildflags.ParseSecretSpecs(c.Secret)
	if err != nil {
		return err
	}
	ssh, err := buildflags.ParseSSHSpecs(c.SSH)
	if err != nil {
		return err
	}
	req, dir, err := c.remoteRequest(secrets, ssh)
	if err != nil {
		return err
	}

	client, err := builderClient(cfg)
	if err != nil {
		return err
	}
	log.G(ctx).Info().Str("url", url).Msg("building remotely")

	s, err := remoteSession(ctx, dir, secrets, ssh)
	if err != nil {
		return err
	}
	defer s.Close()

	if err := followRemote(ctx, client, req, s); err != nil {
		return err
	}

	if partition != nil {
		if err := addImageToPartition(ctx, partition, *req.Output[0].Image); err != nil {
			return fmt.Errorf("adding built image to partition: %w", err)
		}
	}
	return nil
}

// followRemote creates the build, attaches s to it and draws its progress until it ends.
func followRemote(ctx context.Context, client *buildapi.Client, req buildapi.CreateBuildRequest, s *session.Session) (err error) {
	b, err := client.CreateBuild(ctx, req)
	if err != nil {
		return err
	}
	log.G(ctx).Info().Str("id", b.ID).Msg("created build")

	// A live display draws over a line logged after it starts.
	disp, err := progress.NewDisplay(ctx, os.Stderr, progressui.AutoMode)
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

// checkRemoteBuildContext rejects unsupported contexts before using the build service.
func (c *ImageBuildCmd) checkRemoteBuildContext() error {
	if len(c.BuildContext) > 0 {
		return errors.New("--build-context is only supported by the local builder (--builder local)")
	}
	return nil
}

// remoteRequest returns the request for a remote build of c, and the directory its session serves.
func (c *ImageBuildCmd) remoteRequest(secrets []*buildflags.Secret, ssh []*buildflags.SSH) (buildapi.CreateBuildRequest, string, error) {
	if err := c.checkRemoteBuildContext(); err != nil {
		return buildapi.CreateBuildRequest{}, "", err
	}
	if c.Insecure != nil {
		return buildapi.CreateBuildRequest{}, "", errors.New("--insecure does not apply to a remote build")
	}
	if c.Output == "" {
		return buildapi.CreateBuildRequest{}, "", errors.New("a remote build needs --output, the image to push")
	}
	output, err := imagespec.GuessLocation(c.Output)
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

	fi, err := os.Stat(c.Input)
	if errors.Is(err, fs.ErrNotExist) {
		return buildapi.CreateBuildRequest{}, "", fmt.Errorf("build input %q does not exist", c.Input)
	}
	if err != nil {
		return buildapi.CreateBuildRequest{}, "", err
	}
	dir, name := c.Input, ""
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

	src := buildapi.SessionSource(remoteContext)
	req := buildapi.CreateBuildRequest{
		Contexts:   buildapi.BuildContexts{Context: src},
		Platforms:  c.Arch,
		NoCache:    new(c.NoCache),
		Registries: map[string]buildapi.Registry{"*": buildapi.SessionRegistry()},
		Output:     []buildapi.BuildOutput{buildapi.Image(ref.String())},
	}
	if len(c.Metro) > 0 {
		req.Hints = &buildapi.BuildHints{Metros: c.Metro}
	}
	if c.Builder != "" {
		req.Builder = &buildapi.Builder{Name: &c.Builder}
	}
	switch {
	case name == "": // a directory without a Kraftfile builds its Dockerfile
	case build.IsDockerfile(name):
		req.Contexts.Dockerfile = new(src.WithFilename(name))
	default:
		req.Kraftfile = buildapi.KraftfileFrom(src.WithFilename(name))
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
