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

// warned holds the messages of the API warnings that are logged.
var warned sync.Map

// LogWarningOnce logs an API warning one time for each process, also when
// many metros send it.
func LogWarningOnce(ctx context.Context, w platform.ResponseWarning) {
	if _, loaded := warned.LoadOrStore(w.Message, struct{}{}); !loaded {
		platform.LogWarning(ctx, w)
	}
}
