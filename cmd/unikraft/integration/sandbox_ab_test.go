// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package integration

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"

	integ "unikraft.com/cli/internal/integration"
)

func TestSandboxPluginAB(t *testing.T) {
	for _, tag := range []string{"latest", "staging"} {
		t.Run(tag, func(t *testing.T) {
			r := runner(t, true, []string{staging})
			image := integ.Busybox.Build(t, r)
			name := "test-" + uniq()
			r.Run(t, []string{
				"unikraft", "instance", "create",
				"--name", name,
				"--metro", r.MetroName,
				"--image", image,
				"--args", "tail -f /dev/null",
				"--plugin", "name=" + sandboxPlugin + ",rom=plugins/sandbox:" + tag + ",pull-policy=always",
				"--memory", "512",
				"--vcpus", "1",
				"--autostart",
			})
			r.Run(t, []string{"unikraft", "--timeout", "60s", "instance", "wait", "--until", "state==running", name})
			t.Log(r.Run(t, []string{"unikraft", "instance", "inspect", name, "-f", "plugins"}))

			for i := range 10 {
				t.Run(strconv.Itoa(i), func(t *testing.T) {
					out := r.Run(t, []string{"unikraft", "instance", "exec", name, "--no-tty", "--", "sh", "-c", "echo to-stdout; echo to-stderr >&2"})
					assert.Contains(t, out, "to-stdout")
					assert.Contains(t, out, "to-stderr")
				})
			}
			r.Run(t, []string{"unikraft", "instance", "delete", name})
		})
	}
}
