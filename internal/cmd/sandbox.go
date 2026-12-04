// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/MakeNowJust/heredoc"
	"github.com/charmbracelet/x/term"

	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/value"
	"unikraft.com/cloud/sdk/plugins/sandbox"
	xio "unikraft.com/x/io"
	"unikraft.com/x/shell"
	xstdio "unikraft.com/x/stdio"
)

const copyPathSeparator = ":"

type ExecSandboxInstanceCmd struct {
	Target string   `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to run the command on."`
	Cmd    []string `arg:"" name:"command" help:"Command to pass to the instance." placeholder:"cmd"`

	SandboxPluginOpts
	Dir   string   `name:"dir" short:"w" help:"Directory to execute the command from." placeholder:"dir"`
	Env   []string `name:"env" short:"e" sep:"none" help:"Environment variable." placeholder:"<key>=<value>" example:"DEBUG=true"`
	TTY   bool     `name:"tty" short:"t" xor:"tty" help:"Run the command on a terminal, and fail when not run from one."`
	NoTTY bool     `name:"no-tty" short:"T" xor:"tty" help:"Run the command on pipes, even from a terminal."`
}

func (ExecSandboxInstanceCmd) Help() string {
	return heredoc.Docf(`
		Execute a command on an instance which has the sandbox plugin
		loaded.

		The environment given with %[1]s--env%[1]s is the whole environment the
		command sees, not an addition to it.

		Run from a terminal, the command gets a terminal on the instance.
	`, "`")
}

func (cmd ExecSandboxInstanceCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Execute a command on an instance",
			Commands:    []string{"unikraft instance exec my-instance -- echo hello"},
		},
		{
			Description: "Execute a command in a specific working directory",
			Commands:    []string{"unikraft instance exec my-instance --dir /var/lib/app -- ls -la"},
		},
		{
			Description: "Execute a command with environment variables set",
			Commands:    []string{"unikraft instance exec my-instance -e DEBUG=true -- ./start.sh"},
		},
	}
}

func (c *ExecSandboxInstanceCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if _, err := parseEnv(c.Env); err != nil {
		return err
	}

	target, err := resolveSandboxTarget(ctx, stdio, partition, c.Target, c.SandboxPluginOpts)
	if err != nil {
		return err
	}

	return c.runOn(ctx, target, stdio)
}

// runOn runs the command on target and reports what it ended as.
func (c *ExecSandboxInstanceCmd) runOn(ctx context.Context, target sandbox.Target, stdio xstdio.Stdio) error {
	in := stdio.Stdin
	out := xio.Unwrap(stdio.Stdout)

	cmd := target.CommandArgs(ctx, c.Cmd)
	cmd.Dir = c.Dir
	cmd.Env = sandbox.EnvMap(c.Env)
	cmd.Stdout = out
	cmd.Stderr = xio.Unwrap(stdio.Stderr)

	tin, _ := in.(interface{ Fd() uintptr })
	tout, _ := out.(interface{ Fd() uintptr })
	onTerminal := tin != nil && tout != nil && term.IsTerminal(tin.Fd()) && term.IsTerminal(tout.Fd())
	switch {
	case c.TTY && !onTerminal:
		return errors.New("--tty needs standard input and output on a terminal")
	case !c.NoTTY && onTerminal:
		cols, rows, _ := term.GetSize(tout.Fd())
		cmd.Terminal = &sandbox.Terminal{Cols: uint16(cols), Rows: uint16(rows)}

		was, err := term.MakeRaw(tin.Fd())
		if err != nil {
			return fmt.Errorf("putting the terminal in raw mode: %w", err)
		}
		defer func() { _ = term.Restore(tin.Fd(), was) }()

	case in == nil || xio.IsTTYReader(in):
		in = strings.NewReader("")
	}
	cmd.Stdin = in

	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Terminal != nil {
		defer shell.FollowSize(tout.Fd(), func(size shell.WinSize) {
			_ = cmd.Resize(uint16(size.Cols), uint16(size.Rows))
		})()
	}

	code, err := shell.ExitStatus(cmd.Wait())
	if err != nil {
		return err
	}
	if code < 0 {
		code = 128 - code
	}
	if code != 0 {
		return ExitStatus(code)
	}
	return nil
}

// parseEnv is the --env records as the environment they set, or which of them
// is not <key>=<value>.
func parseEnv(records []string) (map[string]string, error) {
	for _, record := range records {
		if !strings.Contains(record, "=") {
			return nil, fmt.Errorf("parsing --env: %q is not <key>=<value>", record)
		}
	}
	env, err := value.Parse[map[string]string](records)
	if err != nil {
		return nil, fmt.Errorf("parsing --env: %w", err)
	}
	return env, nil
}

func resolveSandboxTarget(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition, target string, opts SandboxPluginOpts) (sandbox.Target, error) {
	instance, err := resolvePluginInstance(ctx, stdio, partition, target, opts)
	if err != nil {
		return sandbox.Target{}, err
	}

	return sandboxTargetFor(ctx, instance, opts.PluginName)
}

// resolvePluginInstance is the running instance with the plugin of opts, which it offers to attach.
func resolvePluginInstance(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition, target string, opts SandboxPluginOpts) (Instance, error) {
	instance, err := lookupInstance(ctx, partition, target)
	if err != nil {
		return Instance{}, err
	}

	if missingPlugin(instance, opts.PluginName) != nil {
		if err := attachPlugin(ctx, stdio, partition, instance, opts); err != nil {
			return Instance{}, err
		}
		if instance, err = lookupInstance(ctx, partition, target); err != nil {
			return Instance{}, err
		}
		if err := missingPlugin(instance, opts.PluginName); err != nil {
			return Instance{}, fmt.Errorf("after attaching the plugin: %w", err)
		}
	}

	if !instance.State.IsRunning() {
		return Instance{}, fmt.Errorf("instance %q is not running (state: %s)", instance.Name, string(instance.State))
	}

	return instance, nil
}

// lookupInstance is the one instance target names.
func lookupInstance(ctx context.Context, partition *model.Partition, target string) (Instance, error) {
	key := multimetro.ParseKey(target)

	gettable := partition.WrapGettable(Instance{})
	resources, err := gettable.Get(ctx, []string{key.String()})
	if err != nil {
		return Instance{}, err
	}
	if len(resources) == 0 {
		return Instance{}, fmt.Errorf("instance %q not found", target)
	}
	if len(resources) > 1 {
		var keys []string
		for _, res := range resources {
			keys = append(keys, res.Key().String())
		}
		return Instance{}, fmt.Errorf("ambiguous instance: %s (found %v)", target, keys)
	}

	instance, ok := resources[0].(Instance)
	if !ok {
		return Instance{}, fmt.Errorf("%q is not an instance", target)
	}
	return instance, nil
}

func sandboxTargetFor(ctx context.Context, instance Instance, plugin string) (sandbox.Target, error) {
	c, err := metroClientFor(ctx, instance)
	if err != nil {
		return sandbox.Target{}, err
	}

	sb := c.Sandbox(plugin)
	if sb.Client == nil {
		return sandbox.Target{}, fmt.Errorf("metro %q has no plugin client for %q", c.Metro.Name, plugin)
	}
	return sandbox.Target{
		Client:   sb.Client,
		Instance: instance.Instance,
		Plugin:   plugin,
		Opts:     sb.Opts,
	}, nil
}

// metroClientFor is the client of the metro of instance.
func metroClientFor(ctx context.Context, instance Instance) (multimetro.MetroClient, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return multimetro.MetroClient{}, err
	}

	metro := instance.Key().(multimetro.Key).Metro
	return group.CollectMetro(ctx, g, metro, func(_ context.Context, c multimetro.MetroClient) (multimetro.MetroClient, error) {
		return c, nil
	})
}

type WriteSandboxInstanceCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to write the file to."`
	Local  string `arg:"" name:"local" help:"Local file path to read from."`
	Remote string `arg:"" name:"remote" help:"Remote destination path on the instance."`

	SandboxPluginOpts
	Append  bool `name:"append" help:"Append to the remote file instead of overwriting it."`
	Parents bool `name:"parents" short:"p" help:"Create missing parent directories on the remote path."`
}

func (WriteSandboxInstanceCmd) Help() string {
	return heredoc.Doc(`
		Write a single local file to an instance which has the sandbox
		plugin loaded.
	`)
}

func (cmd WriteSandboxInstanceCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Write a local file to an instance",
			Commands:    []string{"unikraft instance write my-instance ./config.json /etc/app.json"},
		},
		{
			Description: "Write a file, creating parent directories as needed",
			Commands:    []string{"unikraft instance write my-instance ./data.bin /var/lib/app.bin -p"},
		},
		{
			Description: "Append to a file on an instance",
			Commands:    []string{"unikraft instance write my-instance ./extra.log /var/log/app.log --append"},
		},
	}
}

func (c *WriteSandboxInstanceCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if err := sandbox.StatLocalFile(c.Local, "written"); err != nil {
		return err
	}

	target, err := resolveSandboxTarget(ctx, stdio, partition, c.Target, c.SandboxPluginOpts)
	if err != nil {
		return err
	}

	opts := sandbox.UploadOpts{
		Local:   c.Local,
		Remote:  c.Remote,
		Append:  c.Append,
		Parents: c.Parents,
	}

	remote, err := target.Upload(ctx, opts)
	if err != nil {
		return err
	}

	log.G(ctx).Info().
		Str("source", c.Local).
		Str("remote", remote).
		Msg("file written")
	return nil
}

type ReadSandboxInstanceCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to read the file from."`
	Remote string `arg:"" name:"remote" help:"Remote file path to read."`
	Local  string `arg:"" name:"local" optional:"" help:"Local destination path. Defaults to the remote file's base name."`

	SandboxPluginOpts
	Force   bool `name:"force" help:"Overwrite the local file if it already exists."`
	Parents bool `name:"parents" short:"p" help:"Create missing parent directories on the local path."`
}

func (ReadSandboxInstanceCmd) Help() string {
	return heredoc.Doc(`
		Read a single file from an instance which has the sandbox plugin
		loaded.

		The local file is always written as a regular file. Permissions are
		not carried across from the instance.
	`)
}

func (cmd ReadSandboxInstanceCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Read a file from an instance",
			Commands:    []string{"unikraft instance read my-instance /etc/app.json ./config.json"},
		},
		{
			Description: "Read a file into the current directory",
			Commands:    []string{"unikraft instance read my-instance /var/log/app.log"},
		},
		{
			Description: "Read a file, overwriting the local file if it exists",
			Commands:    []string{"unikraft instance read my-instance /var/log/app.log --force"},
		},
	}
}

func (c *ReadSandboxInstanceCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if err := checkLocalName(c.Remote, c.Local); err != nil {
		return err
	}

	target, err := resolveSandboxTarget(ctx, stdio, partition, c.Target, c.SandboxPluginOpts)
	if err != nil {
		return err
	}

	opts := sandbox.DownloadOpts{
		Remote:  c.Remote,
		Local:   c.Local,
		Force:   c.Force,
		Parents: c.Parents,
	}

	local, size, err := target.Download(ctx, opts)
	if err != nil {
		return err
	}

	log.G(ctx).Info().
		Str("remote", c.Remote).
		Str("local", local).
		Int("size", size).
		Msg("file read")
	return nil
}

// checkLocalName fails on Windows when Download names the local file after a
// remote name with ':' or '\', which Windows reads as a stream or a directory.
func checkLocalName(remote, local string) error {
	name := path.Base(remote)
	if runtime.GOOS != "windows" || !strings.ContainsAny(name, `:\`) {
		return nil
	}
	if local != "" && !os.IsPathSeparator(local[len(local)-1]) {
		if info, err := os.Stat(local); err != nil || !info.IsDir() {
			return nil
		}
	}
	return fmt.Errorf("remote name %q is not a valid file name on Windows, give a local file name", name)
}

func parseCopyPath(spec string) (target, filePath string) {
	// A drive letter, as in C:\a.txt, starts a local path on Windows.
	if filepath.VolumeName(spec) != "" {
		return "", spec
	}

	i := strings.Index(spec, copyPathSeparator)
	if i < 0 {
		return "", spec
	}

	head := spec[:i+len(copyPathSeparator)]
	for _, prefix := range []string{multimetro.KeyNamePrefix, multimetro.KeyUUIDPrefix} {
		if head == prefix || strings.HasSuffix(head, multimetro.MetroKeySeparator+prefix) {
			j := strings.Index(spec[i+len(copyPathSeparator):], copyPathSeparator)
			if j < 0 {
				return "", spec
			}
			i += len(copyPathSeparator) + j
			break
		}
	}

	target, filePath = spec[:i], spec[i+len(copyPathSeparator):]

	if target == "" || os.IsPathSeparator(target[0]) || strings.HasPrefix(target, ".") || strings.HasPrefix(target, "~") {
		return "", spec
	}

	return target, filePath
}

type CopySandboxInstanceCmd struct {
	Source      string `arg:"" name:"source" help:"File to copy from, either a local path or <instance>:<path>."`
	Destination string `arg:"" name:"destination" help:"Where to copy it to, either a local path or <instance>:<path>."`

	SandboxPluginOpts
	Force   bool `name:"force" help:"Overwrite the local file if it already exists."`
	Parents bool `name:"parents" short:"p" help:"Create missing parent directories on the destination path."`
}

func (CopySandboxInstanceCmd) Help() string {
	return heredoc.Docf(`
		Copy a single file to or from an instance which has the sandbox
		plugin loaded.

		A path on an instance is written as %[1]s<instance>:<path>%[1]s, optionally
		prefixed with a metro as %[1]s<metro>/<instance>:<path>%[1]s. Exactly one of
		the two paths may name an instance.

		Copying to an instance always overwrites the remote file. Copying
		from one writes a regular local file, without the permissions it
		had on the instance.
	`, "`")
}

func (cmd CopySandboxInstanceCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Copy a local file to an instance",
			Commands:    []string{"unikraft instance copy ./config.json my-instance:/etc/app.json"},
		},
		{
			Description: "Copy a file off an instance",
			Commands:    []string{"unikraft instance copy my-instance:/var/log/app.log ./app.log"},
		},
		{
			Description: "Copy a file into a directory, keeping its name",
			Commands:    []string{"unikraft instance copy my-instance:/var/log/app.log ./logs/"},
		},
		{
			Description: "Copy a file to an instance in a specific metro",
			Commands:    []string{"unikraft instance copy ./data.bin fra/my-instance:/var/lib/app.bin"},
		},
	}
}

func (c *CopySandboxInstanceCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	srcTarget, srcPath := parseCopyPath(c.Source)
	dstTarget, dstPath := parseCopyPath(c.Destination)

	switch {
	case srcTarget != "" && dstTarget != "":
		return fmt.Errorf("cannot copy from one instance to another: copy %q to a local path first", c.Source)

	case srcTarget == "" && dstTarget == "":
		return fmt.Errorf("neither %q nor %q names an instance: a path on an instance is written as <instance>%s<path>", c.Source, c.Destination, copyPathSeparator)

	case dstTarget != "":
		if dstPath == "" {
			dstPath = filepath.Base(srcPath)
		}

		if err := sandbox.StatLocalFile(srcPath, "copied"); err != nil {
			return err
		}

		target, err := resolveSandboxTarget(ctx, stdio, partition, dstTarget, c.SandboxPluginOpts)
		if err != nil {
			return err
		}

		opts := sandbox.UploadOpts{
			Local:   srcPath,
			Remote:  dstPath,
			Parents: c.Parents,
		}

		remote, err := target.Upload(ctx, opts)
		if err != nil {
			return err
		}

		log.G(ctx).Info().
			Str("source", srcPath).
			Str("remote", remote).
			Msg("file written")
		return nil

	default:
		if err := checkLocalName(srcPath, dstPath); err != nil {
			return err
		}

		target, err := resolveSandboxTarget(ctx, stdio, partition, srcTarget, c.SandboxPluginOpts)
		if err != nil {
			return err
		}

		opts := sandbox.DownloadOpts{
			Remote:  srcPath,
			Local:   dstPath,
			Force:   c.Force,
			Parents: c.Parents,
		}

		local, size, err := target.Download(ctx, opts)
		if err != nil {
			return err
		}

		log.G(ctx).Info().
			Str("remote", srcPath).
			Str("local", local).
			Int("size", size).
			Msg("file read")
		return nil
	}
}
