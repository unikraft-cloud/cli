// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

//go:build !js

package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/unikraft/go-archivefs/cpio"
	"github.com/unikraft/go-archivefs/erofs"
)

type unpackInode struct{ ino, nlink uint64 }

func (i unpackInode) GetIno() uint64   { return i.ino }
func (i unpackInode) GetNlink() uint64 { return i.nlink }

func TestUnpackFS(t *testing.T) {
	src := fstest.MapFS{
		"app":           {Mode: fs.ModeDir | 0o555},
		"app/hello.txt": {Data: []byte("hello\n"), Mode: 0o666, Sys: unpackInode{ino: 1, nlink: 2}},
		"app/hard.txt":  {Data: []byte("hello\n"), Mode: 0o666, Sys: unpackInode{ino: 1, nlink: 2}},
		"app/run.sh":    {Data: []byte("#!/bin/sh\n"), Mode: fs.ModeSetuid | 0o777},
		"app/link.txt":  {Data: []byte("hello.txt"), Mode: fs.ModeSymlink | 0o777},
		"dev":           {Mode: fs.ModeDir | 0o755},
		"dev/null":      {Mode: fs.ModeDevice | fs.ModeCharDevice | 0o666},
		"tmp":           {Mode: fs.ModeDir | fs.ModeSticky | 0o777},
	}

	formats := map[string]func(f *os.File) (fs.FS, error){
		"cpio": func(f *os.File) (fs.FS, error) {
			if err := cpio.Create(f, src); err != nil {
				return nil, err
			}
			return cpio.OpenFS(f)
		},
		"erofs": func(f *os.File) (fs.FS, error) {
			if err := erofs.Create(f, src); err != nil {
				return nil, err
			}
			return erofs.Open(f)
		},
	}

	for format, pack := range formats {
		t.Run(format, func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "rootfs"))
			require.NoError(t, err)
			defer f.Close()
			fsys, err := pack(f)
			require.NoError(t, err)

			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			require.NoError(t, err)
			defer root.Close()
			require.NoError(t, unpackFS(t.Context(), root, fsys))

			got, err := os.ReadFile(filepath.Join(dir, "app", "hello.txt"))
			require.NoError(t, err)
			assert.Equal(t, "hello\n", string(got))

			hello, err := os.Stat(filepath.Join(dir, "app", "hello.txt"))
			require.NoError(t, err)
			hard, err := os.Stat(filepath.Join(dir, "app", "hard.txt"))
			require.NoError(t, err)
			assert.True(t, os.SameFile(hello, hard))

			link, err := os.Readlink(filepath.Join(dir, "app", "link.txt"))
			require.NoError(t, err)
			assert.Equal(t, "hello.txt", link)

			_, err = os.Lstat(filepath.Join(dir, "dev", "null"))
			require.ErrorIs(t, err, fs.ErrNotExist)

			if runtime.GOOS != "windows" {
				modes := map[string]fs.FileMode{
					"app":           fs.ModeDir | 0o755,
					"app/hello.txt": 0o666,
					"app/run.sh":    0o777,
					"tmp":           fs.ModeDir | fs.ModeSticky | 0o777,
				}
				for name, mode := range modes {
					info, err := os.Stat(filepath.Join(dir, name))
					require.NoError(t, err)
					assert.Equal(t, mode, info.Mode(), name)
				}
			}
		})
	}
}
