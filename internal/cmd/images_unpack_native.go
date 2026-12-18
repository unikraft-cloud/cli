// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

//go:build !js

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	archivefs "github.com/unikraft/go-archivefs"
	"github.com/unikraft/go-archivefs/cpio"
	"github.com/unikraft/go-archivefs/erofs"
	imagespec "unikraft.com/x/image-spec"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/images"
)

func (c *ImagesUnpackCmd) Run(ctx context.Context) (rerr error) {
	if entries, err := os.ReadDir(c.Dest); len(entries) > 0 {
		return fmt.Errorf("destination directory %q is not empty", c.Dest)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("reading destination directory: %w", err)
	}

	var opts []images.AccessorOpt
	if c.Insecure != nil {
		if len(c.Insecure) > 0 {
			opts = append(opts, images.WithInsecureRegistry(c.Insecure...))
		} else {
			opts = append(opts, images.WithInsecureRegistries())
		}
	}

	access, err := images.Accessor(ctx, opts...)
	if err != nil {
		return err
	}

	src, err := imagespec.GuessLocation(c.Source)
	if err != nil {
		return fmt.Errorf("parsing source image reference: %w", err)
	}
	res, err := access.Resolve(ctx, src)
	if err != nil {
		return fmt.Errorf("resolving source image: %w", err)
	}
	img, err := access.Load(ctx, res, imagespec.Platforms())
	if err != nil {
		return fmt.Errorf("loading source image: %w", err)
	}
	defer img.Close()
	if img.Initrd == nil {
		return fmt.Errorf("image %q has no root filesystem", c.Source)
	}

	// The CPIO and EROFS readers need random access, which a stream does not give.
	tmp, err := os.CreateTemp("", "unikraft-rootfs-*")
	if err != nil {
		return fmt.Errorf("creating temporary file: %w", err)
	}
	defer func() { rerr = errors.Join(rerr, tmp.Close(), os.Remove(tmp.Name())) }()

	rc, _, err := img.Initrd.Open(ctx)
	if err != nil {
		return fmt.Errorf("opening root filesystem: %w", err)
	}
	_, err = io.Copy(tmp, rc)
	if err := errors.Join(err, rc.Close()); err != nil {
		return fmt.Errorf("downloading root filesystem: %w", err)
	}

	var fsys fs.FS
	switch {
	case cpio.IsValidPath(tmp.Name()):
		fsys, err = cpio.OpenFS(tmp)
	case erofs.IsValidPath(tmp.Name()):
		fsys, err = erofs.Open(tmp)
	default:
		return fmt.Errorf("root filesystem of image %q is neither CPIO nor EROFS", c.Source)
	}
	if err != nil {
		return fmt.Errorf("reading root filesystem: %w", err)
	}

	if err := os.MkdirAll(c.Dest, 0o755); err != nil {
		return fmt.Errorf("creating destination directory: %w", err)
	}
	root, err := os.OpenRoot(c.Dest)
	if err != nil {
		return fmt.Errorf("opening destination directory: %w", err)
	}
	defer root.Close()

	if err := unpackFS(ctx, root, fsys); err != nil {
		return fmt.Errorf("unpacking root filesystem: %w", err)
	}

	log.G(ctx).Info().Str("source", c.Source).Str("dest", c.Dest).Msg("unpacked root filesystem")
	return nil
}

// unpackFS writes the directories, regular files, hard links and symbolic links
// of fsys into root, with their modes but without setuid and setgid on files.
func unpackFS(ctx context.Context, root *os.Root, fsys fs.FS) error {
	links := map[uint64]string{}
	return fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil || name == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}

		switch d.Type() {
		case fs.ModeDir:
			if err := root.Mkdir(name, 0o700); err != nil {
				return err
			}
			return root.Chmod(name, info.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSticky)|0o700)
		case fs.ModeSymlink:
			target, err := fs.ReadLink(fsys, name)
			if err != nil {
				return err
			}
			return root.Symlink(target, name)
		case 0:
			if archivefs.GetNlink(info.Sys()) > 1 {
				ino := archivefs.GetIno(info.Sys())
				if first, ok := links[ino]; ok {
					return root.Link(first, name)
				}
				links[ino] = name
			}
			src, err := fsys.Open(name)
			if err != nil {
				return err
			}
			defer src.Close()
			dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
			if err != nil {
				return err
			}
			_, err = io.Copy(dst, src)
			return errors.Join(err, dst.Chmod(info.Mode().Perm()), dst.Close())
		}

		log.G(ctx).Warn().Str("path", name).Str("mode", d.Type().String()).Msg("skipping special file")
		return nil
	})
}
