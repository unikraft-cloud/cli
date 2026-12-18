// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package value

import (
	"encoding"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"reflect"
)

// TextOptions are json/v2 options that write every scalar with a text form
// as that text, however deeply nested, and read scalars back through
// UnmarshalText. So a number counts in the type's own unit, as on the command
// line, not in the unit of its JSON form.
var TextOptions = json.JoinOptions(
	jsonv1.DefaultOptionsV1(),
	json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, v encoding.TextMarshaler) error {
		if !isScalar(v) {
			return errors.ErrUnsupported
		}
		text, err := v.MarshalText()
		if err != nil {
			return err
		}
		return enc.WriteToken(jsontext.String(string(text)))
	})),
	json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, v encoding.TextUnmarshaler) error {
		if !isScalar(v) {
			return errors.ErrUnsupported
		}
		switch dec.PeekKind() {
		case '"', '0', 't', 'f':
		default:
			return errors.ErrUnsupported
		}
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		return v.UnmarshalText([]byte(tok.String()))
	})),
)

func isScalar(v any) bool {
	switch reflect.Indirect(reflect.ValueOf(v)).Kind() {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
