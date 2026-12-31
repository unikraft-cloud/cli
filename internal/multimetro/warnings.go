// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package multimetro

import (
	"context"
	"sync"

	"unikraft.com/cloud/sdk/platform"
)

// NewWarningHandler returns a handler that logs each API warning one time,
// also when many metros that share the handler send it.
func NewWarningHandler() func(context.Context, platform.ResponseWarning) {
	var warned sync.Map
	return func(ctx context.Context, w platform.ResponseWarning) {
		if _, loaded := warned.LoadOrStore(w.Message, struct{}{}); !loaded {
			platform.LogWarning(ctx, w)
		}
	}
}
