// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	jujuerrors "github.com/juju/errors"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/httpclient"
	"unikraft.com/cli/internal/jason"
	"unikraft.com/cli/pkg/config"
	xstdio "unikraft.com/x/stdio"
)

type APICmd struct {
	Endpoint string   `arg:"" help:"API endpoint path (e.g. /v1/instances). May be a full URL, in which case the metro endpoint is ignored."`
	Method   string   `short:"X" name:"method" help:"HTTP method to use. Defaults to GET, or POST if data is provided." placeholder:"method"`
	Metro    string   `help:"Metro to target. Defaults to the profile's default metro." placeholder:"name"`
	Header   []string `short:"H" name:"header" help:"Add an HTTP header in 'Key: Value' format. May be repeated."`
	Data     string   `short:"d" name:"data" help:"(deprecated) Use positional arguments instead." hidden:""`
	Insecure bool     `short:"k" name:"insecure" help:"Skip TLS certificate verification."`
	Args     []string `arg:"" optional:"" name:"data" help:"Request body data. Can be JSON (e.g. '{\"key\":\"val\"}'), nested JSON (e.g. key=val or \"key=line value\"), @file, or @- (stdin)."`
}

func (c *APICmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return err
	}

	var (
		reqURL   string
		insecure bool
		trusted  bool
	)
	if strings.HasPrefix(c.Endpoint, "http://") || strings.HasPrefix(c.Endpoint, "https://") {
		reqURL = c.Endpoint
		// Only attach credentials if the host matches a configured metro for
		// the current profile, to avoid leaking the bearer token to
		// arbitrary hosts.
		u, err := url.Parse(reqURL)
		if err != nil {
			return jujuerrors.Annotate(err, "parsing endpoint URL")
		}
		for _, metro := range profile.Metros {
			mu, err := url.Parse(metro.Endpoint)
			if err != nil {
				continue
			}
			pu, err := url.Parse(metro.Proxy)
			if err != nil {
				continue
			}
			if mu.Host == u.Host || (pu.Host != "" && pu.Host == u.Host) {
				trusted = true
				insecure = ptr.ZeroIfNil(metro.Insecure)
				break
			}
		}
	} else {
		metroName := c.Metro
		if metroName == "" {
			metroName = profile.GetDefaultMetro()
		}
		if metroName == "" {
			return jujuerrors.New("no metro specified and no default metro set for the current profile")
		}

		var metro *config.Metro
		for i := range profile.Metros {
			if profile.Metros[i].Name == metroName {
				metro = &profile.Metros[i]
				break
			}
		}
		if metro == nil {
			return jujuerrors.Errorf("metro %q is not configured in profile %q", metroName, profile.Name)
		}

		path := c.Endpoint
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		reqURL = strings.TrimRight(metro.URL(), "/") + path
		insecure = ptr.ZeroIfNil(metro.Insecure)
		trusted = true
	}
	if c.Insecure {
		insecure = true
	}

	// Resolve the request body.
	bodyBytes, err := c.resolveBody(ctx, stdio)
	if err != nil {
		return err
	}

	method := strings.ToUpper(c.Method)
	if method == "" {
		if c.Data != "" || len(c.Args) > 0 {
			method = http.MethodPost
		} else {
			method = http.MethodGet
		}
	}

	var bodyReader io.Reader
	if bodyBytes != nil {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return err
	}
	if trusted {
		req.Header.Set("Authorization", "Bearer "+profile.Token)
	}
	req.Header.Set("Accept", "application/json")
	if bodyBytes != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range c.Header {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			return jujuerrors.Errorf("invalid header %q: expected 'Key: Value'", h)
		}
		req.Header.Set(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	log.G(ctx).
		Debug().
		Str("method", method).
		Str("url", reqURL).
		Msg("sending API request")

	resp, err := httpclient.GetClient(insecure).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if len(raw) > 0 {
		if json.Valid(raw) {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, raw, "", "  "); err == nil {
				pretty.WriteByte('\n')
				if _, err := stdio.Stdout.Write(pretty.Bytes()); err != nil {
					return err
				}
			} else {
				if _, err := stdio.Stdout.Write(raw); err != nil {
					return err
				}
			}
		} else {
			if _, err := stdio.Stdout.Write(raw); err != nil {
				return err
			}
			if !bytes.HasSuffix(raw, []byte("\n")) {
				fmt.Fprintln(stdio.Stdout)
			}
		}
	}

	if resp.StatusCode >= 400 {
		return jujuerrors.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return nil
}

// resolveBody builds the request body. Each argument is one item, while -d,
// @file and @- are the whole body, which items can only extend when it is a
// JSON object.
func (c *APICmd) resolveBody(ctx context.Context, stdio xstdio.Stdio) ([]byte, error) {
	var (
		body     []byte
		bodyFrom string
		items    []jason.Item
	)

	if c.Data != "" {
		log.G(ctx).Warn().Msg("-d/--data is deprecated; use positional arguments instead")
		raw, err := readBodySource(c.Data, stdio)
		if err != nil {
			return nil, err
		}
		body, bodyFrom = raw, "-d"
	}

	for _, arg := range c.Args {
		if strings.HasPrefix(arg, "@") {
			if body != nil {
				return nil, fmt.Errorf("%s: the body is already given by %s", arg, bodyFrom)
			}
			raw, err := readBodySource(arg, stdio)
			if err != nil {
				return nil, err
			}
			body, bodyFrom = raw, arg
			continue
		}

		item, err := jason.ParseItem(arg)
		if err != nil {
			return nil, err
		}
		if item, err = readItemFile(item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}

	if len(items) == 0 {
		return body, nil
	}

	if body != nil {
		var obj map[string]any
		if json.Unmarshal(body, &obj) != nil {
			return nil, fmt.Errorf("%s: only a JSON object body can be combined with items", bodyFrom)
		}
		items = slices.Insert(items, 0, jason.Item{Value: string(body), Raw: true})
	}

	var data any
	if err := jason.UnmarshalItems(items, &data); err != nil {
		return nil, err
	}
	return json.Marshal(data)
}

// readItemFile replaces the value of key=@file and key:=@file with the content
// of the file; key=\@ keeps a literal @.
func readItemFile(item jason.Item) (jason.Item, error) {
	switch {
	case item.Path == nil:
	case strings.HasPrefix(item.Value, `\@`):
		item.Value = item.Value[1:]
	case strings.HasPrefix(item.Value, "@"):
		raw, err := os.ReadFile(item.Value[1:])
		if err != nil {
			return item, jujuerrors.Annotatef(err, "reading %s", item.Value)
		}
		item.Value = string(raw)
	}
	return item, nil
}

// readBodySource reads a body source from stdin, file, or inline text
func readBodySource(source string, stdio xstdio.Stdio) ([]byte, error) {
	var raw []byte
	var err error
	switch {
	case source == "@-":
		raw, err = io.ReadAll(stdio.Stdin)
		if err != nil {
			return nil, jujuerrors.Annotate(err, "reading request body from stdin")
		}
	case strings.HasPrefix(source, "@"):
		raw, err = os.ReadFile(source[1:])
		if err != nil {
			return nil, jujuerrors.Annotatef(err, "reading %s", source)
		}
	default:
		raw = []byte(source)
	}
	return raw, nil
}

func (APICmd) Help() string {
	return `The API command allows you to make direct HTTP requests to the Unikraft Cloud API
without using a higher-level CLI subcommand. This is useful for endpoints that
do not yet have a dedicated command, or for scripting advanced workflows.

REQUEST BODY SYNTAX

The request body can be specified as positional arguments. Each argument is
one of:

  @file        Send a file on disk as the body.
  @-           Send standard input (stdin) as the body.
  {...}        Inline JSON object (merges with other arguments).
  [...]        Inline JSON array (replaces the entire body).
  key=value    Set a key to a literal string value.
  key:=raw     Set a key to a raw JSON value (number, boolean, null, object,
               or array constructed from raw JSON).
  key=@file    Set a key to the text of a file.
  key:=@file   Set a key to the JSON of a file.

Each argument is exactly one item, even if it contains spaces. The body from
@file or @- is sent as it is, and can only be combined with other arguments if
it is a JSON object, which they then extend.

NESTED JSON SYNTAX

key=value / key:=raw forms can be used to build complex nested
structures:

  key[sub]=value
      Sets a nested key inside an object. Multiple bracket segments create
      deeply nested objects.
      Example: user[name]=Alice user[age]:=30
      Produces: {"user":{"name":"Alice","age":30}}

  key[]=value
      Appends a value to an array. Multiple [] arguments add more elements.
      Example: apps[]=Terminal apps[]=Desktop
      Produces: {"apps":["Terminal","Desktop"]}

  key[][sub]=value
      Creates a new object, assigns the sub-key inside it, and appends the
      whole object to the array. Further [sub] segments nest deeper.
      Example: arr[][key]=value arr[][count]:=42
      Produces: {"arr":[{"key":"value"},{"count":42}]}

  key[N]=value
      Assigns at a specific numeric index in an array. Gaps are padded with
      null. The maximum index is 10000.
      Example: arr[0]=first arr[2]=third
      Produces: {"arr":["first",null,"third"]}

TOP-LEVEL ARRAY SYNTAX

When the first argument starts with a bracket (e.g. [0][key]=value or
[]=value), the root of the request body becomes a JSON array instead of an
object.

  [N][key]=value
      Creates an array of objects and assigns at index N.
      Example: [0][type]=platform [0][name]=desktop [1][type]=platform [1][name]=web
      Produces: [{"type":"platform","name":"desktop"},{"type":"platform","name":"web"}]

  []=value
      Appends raw values to the root array.
      Example: []=a []=b []=c
      Produces: ["a","b","c"]

  []:=raw
      Appends a raw JSON value (number, boolean, null) to the root array.
      Example: []:=1 []:=2 []:=3
      Produces: [1,2,3]

RAW JSON VALUES

Use the := operator (instead of =) to pass a raw JSON value:

  count:=42           Number, not a string.
  active:=true        Boolean.
  data:=null          Null value.
  nested:={"a":1}     Nested JSON object.
  arr:=["x","y"]      Nested JSON array.

ESCAPING

Special characters in key names can be escaped with a backslash:

  key\[sub\]=value    Literal bracket in key name.
  key\=value=test     Literal equals sign in key name.
  key[\\]=value       Literal backslash in key name.
  key[\1]=value       Force a numeric segment to be treated as a string map
                      key instead of an array index.
  key=\@value         Literal @ at the start of a value.

MULTIPLE ARGUMENTS

Arguments are processed in order; later values overwrite earlier ones at the
same path.

WHITESPACE IN VALUES

If a value contains spaces, quote the entire argument:
  unikraft api /v1/volumes "name=my test volume" stars:=54000

EXAMPLES

The examples below demonstrate many of the syntax forms described above.`
}

func (APICmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "List instances in the default metro",
			Commands: []string{
				"unikraft api /v1/instances",
			},
		},
		{
			Description: "Get the current user's quotas",
			Commands: []string{
				"unikraft api /v1/users/quotas",
			},
		},
		{
			Description: "Inspect a specific instance by UUID",
			Commands: []string{
				"unikraft api /v1/instances/abc123-...-def456",
			},
		},
		{
			Description: "Create a new 256MB volume with raw JSON values",
			Commands: []string{
				`unikraft api /v1/volumes --metro=fra name=data size_mb:=256`,
			},
		},
		{
			Description: "Set nested object keys using bracket notation",
			Commands: []string{
				`unikraft api /v1/instances user[name]=Alice user[age]:=30 user[role]=admin`,
			},
		},
		{
			Description: "Append values to an array with key[]= syntax",
			Commands: []string{
				`unikraft api /v1/volumes tags[]=prod tags[]=critical`,
			},
		},
		{
			Description: "Append objects to an array using key[][sub]= syntax",
			Commands: []string{
				`unikraft api /v1/instances volumes[][id]=vol-abc volumes[][mount]=/data`,
			},
		},
		{
			Description: "Create a top-level JSON array with [N][key]=value syntax",
			Commands: []string{
				`unikraft api /v1/batch [0][type]=platform [0][name]=desktop [1][type]=platform [1][name]=web`,
			},
		},
		{
			Description: "Build a root array of raw values with []:= syntax",
			Commands: []string{
				`unikraft api /v1/items []:=42 []:=true []:=null`,
			},
		},
		{
			Description: "Assign at a specific array index with padding",
			Commands: []string{
				`unikraft api /v1/config errors[0]=first errors[2]=third`,
			},
		},
		{
			Description: "Merge an inline JSON object with key=value arguments",
			Commands: []string{
				`unikraft api /v1/volumes {"existing":"value"} name=new-volume`,
			},
		},
		{
			Description: "Pass a full JSON literal as the request body",
			Commands: []string{
				`unikraft api /v1/volumes '{"name":"test","size_mb":256}'`,
			},
		},
		{
			Description: "Create resources from a JSON file",
			Commands: []string{
				"unikraft api /v1/volumes @volume.json",
			},
		},
		{
			Description: "Pipe a request body in from stdin",
			Commands: []string{
				"unikraft api /v1/volumes @-",
			},
		},
		{
			Description: "Pass a value containing spaces (quote the argument)",
			Commands: []string{
				`unikraft api /v1/volumes "name=test volume" stars:=54000`,
			},
		},
		{
			Description: "Force a numeric segment as a string map key with backslash escaping",
			Commands: []string{
				`unikraft api /v1/config object[\1]=stringified object[\100]=same`,
			},
		},
		{
			Description: "Escape special characters in key names with backslash",
			Commands: []string{
				`unikraft api /v1/config "foo\[bar\]:=1" "baz[\[]:=2"`,
			},
		},
		{
			Description: "Send custom headers and skip TLS verification",
			Commands: []string{
				"unikraft api /v1/instances -H 'X-Debug: true' -k",
			},
		},
		{
			Description: "Delete an instance by UUID",
			Commands: []string{
				"unikraft api /v1/instances/abc123-...-def456 -X DELETE",
			},
		},
		{
			Description: "Check the health of the API",
			Commands: []string{
				"unikraft api /v1/healthz",
			},
		},
	}
}
