// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	xstdio "unikraft.com/x/stdio"
)

func testStdio() xstdio.Stdio {
	return xstdio.Stdio{
		Stdin:  &bytes.Buffer{},
		Stdout: io.Discard,
		Stderr: io.Discard,
	}
}

func TestAPICmd_ResolveBody_PositionalKeyValue(t *testing.T) {
	c := &APICmd{Args: []string{"name=val", "count:=42"}}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "val", got["name"])
	assert.InDelta(t, float64(42), got["count"], 0.01)
}

func TestAPICmd_ResolveBody_TopLevelArray(t *testing.T) {
	c := &APICmd{Args: []string{
		"[0][type]=platform",
		"[0][name]=desktop",
		"[1][type]=platform",
		"[1][name]=web",
	}}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)

	var got []map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	require.Len(t, got, 2)
	assert.Equal(t, "desktop", got[0]["name"])
	assert.Equal(t, "web", got[1]["name"])
}

func TestAPICmd_ResolveBody_TopLevelArrayRejectsMixedShallowKey(t *testing.T) {
	// Regression guard: a plain key=value argument mixed in with top-level
	// array syntax must be rejected end-to-end through resolveBody, not
	// silently collapse the whole body down to the stray key's value.
	c := &APICmd{Args: []string{
		"[0][type]=platform",
		"name=value",
	}}
	_, err := c.resolveBody(context.Background(), testStdio())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot perform key-based access on array")
}

func TestAPICmd_ResolveBody_AtFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"from":"file"}`), 0o644))

	c := &APICmd{Args: []string{"@" + path}}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "file", got["from"])
}

func TestAPICmd_ResolveBody_AtFileWithInlineArgs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"from":"file"}`), 0o644))

	c := &APICmd{Args: []string{"@" + path, "name=val"}}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "file", got["from"])
	assert.Equal(t, "val", got["name"])
}

func TestAPICmd_ResolveBody_AtStdin(t *testing.T) {
	stdio := testStdio()
	stdio.Stdin = strings.NewReader(`{"from":"stdin"}`)

	c := &APICmd{Args: []string{"@-"}}
	body, err := c.resolveBody(context.Background(), stdio)
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "stdin", got["from"])
}

func TestAPICmd_ResolveBody_LegacyDataRawFallback(t *testing.T) {
	c := &APICmd{Data: "hello world"}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)
	assert.Equal(t, []byte("hello world"), body)
}

func TestAPICmd_ResolveBody_DataWithArgsStillRequiresStructuredSyntax(t *testing.T) {
	c := &APICmd{Data: "foo:=invalid", Args: []string{"name=val"}}
	_, err := c.resolveBody(context.Background(), testStdio())
	require.Error(t, err)
}

func TestAPICmd_ResolveBody_NoSources(t *testing.T) {
	c := &APICmd{}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)
	assert.Nil(t, body)
}

func TestAPICmd_ResolveBody_OneItemPerArgument(t *testing.T) {
	t.Parallel()

	tests := []struct {
		args []string
		want string
	}{
		{[]string{"text=head -1 x"}, `{"text":"head -1 x"}`},
		{[]string{"text=a true null 5"}, `{"text":"a true null 5"}`},
		{[]string{"text=a b=c"}, `{"text":"a b=c"}`},
		{[]string{"text=a {\"x\":1}"}, `{"text":"a {\"x\":1}"}`},
		{[]string{"text=a", "b=c"}, `{"b":"c","text":"a"}`},
		{[]string{"text=line\nnext"}, `{"text":"line\nnext"}`},
	}
	for _, tt := range tests {
		t.Run(tt.args[0], func(t *testing.T) {
			t.Parallel()

			c := &APICmd{Args: tt.args}
			body, err := c.resolveBody(context.Background(), testStdio())
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(body))
		})
	}
}

func TestAPICmd_ResolveBody_AtFileIsTheRawBody(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "body.txt")
	require.NoError(t, os.WriteFile(path, []byte("a=1 b=2"), 0o644))

	c := &APICmd{Args: []string{"@" + path}}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)
	assert.Equal(t, "a=1 b=2", string(body))
}

func TestAPICmd_ResolveBody_AtFileThatIsNotAnObjectRejectsItems(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "body.json")
	require.NoError(t, os.WriteFile(path, []byte(`[1,2]`), 0o644))

	c := &APICmd{Args: []string{"@" + path, "name=val"}}
	_, err := c.resolveBody(context.Background(), testStdio())
	require.ErrorContains(t, err, "only a JSON object body")
}

func TestAPICmd_ResolveBody_OnlyOneBody(t *testing.T) {
	t.Parallel()

	stdio := testStdio()
	stdio.Stdin = strings.NewReader(`{}`)

	c := &APICmd{Data: `{}`, Args: []string{"@-"}}
	_, err := c.resolveBody(context.Background(), stdio)
	require.ErrorContains(t, err, "already given by -d")
}

func TestAPICmd_ResolveBody_ItemFromFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	text := filepath.Join(dir, "text.txt")
	obj := filepath.Join(dir, "obj.json")
	require.NoError(t, os.WriteFile(text, []byte("hello -1\nworld"), 0o644))
	require.NoError(t, os.WriteFile(obj, []byte(`{"a":1}`), 0o644))

	c := &APICmd{Args: []string{"text=@" + text, "obj:=@" + obj, `at=\@home`}}
	body, err := c.resolveBody(context.Background(), testStdio())
	require.NoError(t, err)
	assert.JSONEq(t, `{"text":"hello -1\nworld","obj":{"a":1},"at":"@home"}`, string(body))
}

func TestAPICmd_ResolveBody_LaterArgumentWins(t *testing.T) {
	t.Parallel()

	tests := []struct {
		args []string
		want string
	}{
		{[]string{"@-", "name=item"}, `{"name":"item","size_mb":256}`},
		{[]string{"name=item", "@-"}, `{"name":"stdin","size_mb":256}`},
		{[]string{"size_mb:=1", "@-", "name=item"}, `{"name":"item","size_mb":256}`},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Parallel()

			stdio := testStdio()
			stdio.Stdin = strings.NewReader(`{"name":"stdin","size_mb":256}`)

			c := &APICmd{Args: tt.args}
			body, err := c.resolveBody(t.Context(), stdio)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(body))
		})
	}
}

func TestAPICmd_ResolveBody_IgnoresBlanks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{"empty stdin", "", []string{"@-"}, ""},
		{"blank stdin", "\n", []string{"@-"}, ""},
		{"empty stdin with an item", "", []string{"@-", "name=item"}, `{"name":"item"}`},
		{"an empty argument", "", []string{"name=item", ""}, `{"name":"item"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stdio := testStdio()
			stdio.Stdin = strings.NewReader(tt.stdin)

			c := &APICmd{Args: tt.args}
			body, err := c.resolveBody(t.Context(), stdio)
			require.NoError(t, err)
			if tt.want == "" {
				assert.Nil(t, body)
				return
			}
			assert.JSONEq(t, tt.want, string(body))
		})
	}
}

func TestAPICmd_ResolveBody_BodyThatCannotTakeItems(t *testing.T) {
	t.Parallel()

	tests := []struct {
		stdin   string
		wantErr string
	}{
		{`null`, "@-: only a JSON object body can be combined with items"},
		{`{"a":1,}`, "with items: invalid character '}'"},
	}
	for _, tt := range tests {
		t.Run(tt.stdin, func(t *testing.T) {
			t.Parallel()

			stdio := testStdio()
			stdio.Stdin = strings.NewReader(tt.stdin)

			c := &APICmd{Args: []string{"@-", "name=item"}}
			_, err := c.resolveBody(t.Context(), stdio)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestAPICmd_ResolveBody_KeepsLargeIntegers(t *testing.T) {
	t.Parallel()

	stdio := testStdio()
	stdio.Stdin = strings.NewReader(`{"id":9007199254740993}`)

	c := &APICmd{Args: []string{"@-", "ref:=9007199254740995"}}
	body, err := c.resolveBody(t.Context(), stdio)
	require.NoError(t, err)
	assert.Equal(t, `{"id":9007199254740993,"ref":9007199254740995}`, string(body))
}
