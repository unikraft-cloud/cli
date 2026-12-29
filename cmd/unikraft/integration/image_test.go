// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/containerd/continuity/fs/fstest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	integ "unikraft.com/cli/internal/integration"
)

func TestImages(t *testing.T) {
	t.Run("inspect", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})
		out := r.Run(t, []string{"unikraft", "image", "inspect", "nginx:latest"})
		assert.Regexp(t, `ref:\s+nginx`, out)
		assert.Regexp(t, `config:`, out)
		assert.Regexp(t, `kernel:`, out)
		assert.Regexp(t, `kernel-dbg:`, out)
	})

	t.Run("copy-inspect-delete", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})

		imageTag := uniq()
		imageName := r.Profile.Organization + "/nginx-copy:" + imageTag
		imageFull := fmt.Sprintf("%s/%s", r.Metro.Index().Host, imageName)

		r.Run(t, []string{"unikraft", "image", "copy", "nginx:latest", imageFull})

		out := r.Run(t, []string{"unikraft", "image", "inspect", imageFull})
		assert.Regexp(t, `ref:\s+.*`+imageName, out)
		assert.Regexp(t, `config:`, out)
		assert.Regexp(t, `kernel:`, out)
		assert.Regexp(t, `kernel-dbg:`, out)
		r.Run(t, []string{"unikraft", "image", "delete", imageFull})
	})

	t.Run("copy-generic", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})
		// Docker Hub limits anonymous pulls, so the image comes from its AWS mirror.
		source := "public.ecr.aws/docker/library/busybox:1.37"
		// A local registry of a node takes no index of several images, so the copy goes to an OCI layout.
		layout := "oci-layout://" + filepath.Join(t.TempDir(), "busybox") + ":v1"

		r.Run(t, []string{"unikraft", "image", "copy", source, layout})

		// The copy keeps the digest of the index.
		digest := regexp.MustCompile(`digest:\s+(sha256:[0-9a-f]{64})`)
		want := digest.FindStringSubmatch(r.Run(t, []string{"unikraft", "image", "inspect", source}))
		require.NotNil(t, want)
		got := digest.FindStringSubmatch(r.Run(t, []string{"unikraft", "image", "inspect", layout}))
		require.NotNil(t, got)
		assert.Equal(t, want[1], got[1])
	})

	t.Run("list-namespace", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})
		namespace := r.Profile.Organization
		imageName := namespace + "/nginx-ns:" + uniq()
		imageFull := fmt.Sprintf("%s/%s", r.Metro.Index().Host, imageName)
		r.Run(t, []string{"unikraft", "image", "copy", "nginx:latest", imageFull})

		out := r.Run(t, []string{"unikraft", "image", "list"})
		assert.Contains(t, out, imageName, "unfiltered listing should include the image")

		out = r.Run(t, []string{"unikraft", "image", "list", "--namespace", namespace})
		assert.Contains(t, out, imageName)

		// A different namespace excludes it.
		out = r.Run(t, []string{"unikraft", "image", "list", "--namespace", "official"})
		assert.NotContains(t, out, imageName)

		// The match is exact rather than a prefix, so a namespace that
		// merely extends ours must not select the image either.
		out = r.Run(t, []string{"unikraft", "image", "list", "--namespace", namespace + "x"})
		assert.NotContains(t, out, imageName)

		// The flag is repeatable and unions its values.
		out = r.Run(t, []string{
			"unikraft", "image", "list",
			"--namespace", "official",
			"--namespace", namespace,
		})
		assert.Contains(t, out, imageName)
	})

	t.Run("list-without-metro", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})
		profile := r.Config.Profiles[r.Profile.Name]
		profile.Metros = nil
		r.Config.Profiles[r.Profile.Name] = profile
		require.NoError(t, r.Config.Save())

		r.Run(t, []string{"unikraft", "image", "list"})
	})

	t.Run("copy-local-archive", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})
		archive := filepath.Join(t.TempDir(), "nginx.oci.tar")
		imageTag := uniq()
		imageName := r.Profile.Organization + "/nginx-archive:" + imageTag
		imageFull := fmt.Sprintf("%s/%s", r.Metro.Index().Host, imageName)

		r.Run(t, []string{"unikraft", "image", "copy", "nginx:latest", archive})
		assert.FileExists(t, archive)

		out := r.Run(t, []string{"unikraft", "image", "inspect", archive})
		assert.Regexp(t, `digest:\s+sha256:`, out)
		assert.Regexp(t, `config:`, out)

		r.Run(t, []string{"unikraft", "image", "copy", archive, imageFull})
		out = r.Run(t, []string{"unikraft", "image", "inspect", imageFull})
		assert.Regexp(t, `ref:\s+.*`+imageName, out)

		r.Run(t, []string{"unikraft", "image", "delete", imageFull})
	})

	t.Run("build-architecture", func(t *testing.T) {
		r := runner(t, true, []string{staging, stable})
		imageName := r.Profile.Organization + "/rom-arch-e2e:" + uniq()

		dir := writeRomProject(t)

		r.Run(t, []string{"unikraft", "build", "rom", "--arch", "arm64", "--output", imageName}, integ.WithWorkDir(dir))
		out := r.Run(t, []string{"unikraft", "image", "inspect", imageName})
		assert.Regexp(t, `platform:\s+kraftcloud/arm64`, out)
		assert.NotRegexp(t, `platform:\s+kraftcloud/x86_64`, out)

		r.Run(t, []string{"unikraft", "image", "delete", imageName})
	})

	t.Run("unpack", func(t *testing.T) {
		for _, format := range []string{"cpio", "erofs"} {
			t.Run(format, func(t *testing.T) {
				r := runner(t, true, []string{staging, stable})
				image := r.Profile.Organization + "/unpack-" + format + "-e2e:" + uniq()

				dir := t.TempDir()
				require.NoError(t, fstest.Apply(
					fstest.CreateFile("Dockerfile", []byte(`
FROM busybox:latest
RUN mkdir -p /app && echo "unpack-e2e" > /app/hello.txt
`), 0o644),
					fstest.CreateFile("Kraftfile", fmt.Appendf(nil, `
spec: v0.7
name: unpack-%s-e2e
runtime: base-compat:latest
rootfs:
  format: %s
  source: ./Dockerfile
cmd: ["sh"]
`, format, format), 0o644),
				).Apply(dir))

				r.Run(t, []string{"unikraft", "build", ".", "--output", image}, integ.WithWorkDir(dir))

				out := t.TempDir()
				r.Run(t, []string{"unikraft", "image", "unpack", image, out})

				got, err := os.ReadFile(filepath.Join(out, "app", "hello.txt"))
				require.NoError(t, err)
				assert.Equal(t, "unpack-e2e\n", string(got))

				msg := r.Run(t, []string{"unikraft", "image", "unpack", image, out}, integ.ExpectFail())
				assert.Contains(t, msg, "is not empty")

				r.Run(t, []string{"unikraft", "image", "delete", image})
			})
		}
	})
}

// writeRomProject creates a ROM-only project, which builds for any
// architecture without pulling a runtime kernel.
func writeRomProject(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, fstest.Apply(
		fstest.CreateDir("rom", 0o755),
		fstest.CreateDir("rom/myrom", 0o755),
		fstest.CreateFile("rom/myrom/hello.txt", []byte("Hello from ROM!\n"), 0o644),
		fstest.CreateFile("rom/Kraftfile", []byte(`
spec: v0.7
name: rom-arch-e2e
roms:
  - source: ./myrom
    format: erofs
`), 0o644),
	).Apply(dir))
	return dir
}
