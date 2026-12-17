// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package model

import "iter"

func (f *Field) heldHyperlinker() (Hyperlinker, bool) {
	for _, link := range f.Links {
		if h, ok := link.(Hyperlinker); ok {
			return h, true
		}
	}
	return nil, false
}

// HyperlinkScope returns the Hyperlinker that the subfields of f are in: the
// link that f holds, or else outer, that of the model or link f is in.
func (f *Field) HyperlinkScope(outer Hyperlinker) Hyperlinker {
	if held, ok := f.heldHyperlinker(); ok {
		return held
	}
	if f.IsHyperlinker {
		return nil
	}
	return outer
}

// Hyperlinker returns what f links to when displayed, or nil. outer is the
// Hyperlinker of the model or link that f is in.
func (f *Field) Hyperlinker(outer Hyperlinker) Hyperlinker {
	held, ok := f.heldHyperlinker()
	switch {
	case ok && (f.Hyperlinked || f.Value != nil):
		return held
	case f.Hyperlinked && !f.IsHyperlinker:
		return outer
	}
	return nil
}

// IterHyperlinks iterates like IterFields over the pruned fields at spec,
// with what each links to. owner is the model that fields are of.
func IterHyperlinks(owner Hyperlinker, fields []Field, spec FieldPath) iter.Seq2[*Field, Hyperlinker] {
	return func(yield func(*Field, Hyperlinker) bool) {
		iterHyperlinksAt(owner, nil, fields, spec, yield)
	}
}

func iterHyperlinksAt(outer Hyperlinker, parent *Field, fields []Field, spec FieldPath, yield func(*Field, Hyperlinker) bool) bool {
	if len(spec) == 0 {
		return iterHyperlinks(outer, fields, yield)
	}
	for i := range fields {
		field := &fields[i]
		if spec[0] != field.Name && (spec[0] != "*" || parent == nil || parent.Elem == nil) {
			continue
		}
		if len(spec) == 1 {
			if !iterHyperlinks(outer, fields[i:i+1], yield) {
				return false
			}
		} else if !iterHyperlinksAt(field.HyperlinkScope(outer), field, field.Subfields, spec[1:], yield) {
			return false
		}
	}
	return true
}

func iterHyperlinks(outer Hyperlinker, fields []Field, yield func(*Field, Hyperlinker) bool) bool {
	for i := range fields {
		field := PruneFields(fields[i])
		if !yield(&field, field.Hyperlinker(outer)) {
			return false
		}
		if !iterHyperlinks(field.HyperlinkScope(outer), field.Subfields, yield) {
			return false
		}
	}
	return true
}
