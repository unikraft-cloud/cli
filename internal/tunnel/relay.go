// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package tunnel

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v5"

	"unikraft.com/x/log"
)

// tunnelRelay relays connections from a local listener to a remote host over TLS.
// NOTE(craciunoiuc): Protocol and heartbeat encoding can be found at:
// https://github.com/unikraft-cloud/catalog/tree/prod-staging/library/official/utils/tunlr/1.0
type tunnelRelay struct {
	localAddr      string
	remoteAddr     string
	connectionType string
	auth           string
	name           string
	nameAddr       string
	insecure       bool
}

const (
	tunnelHeartbeat = "\xf0\x9f\x91\x8b\xf0\x9f\x90\x92\x00"

	tunnelReadyTimeout = time.Minute
	tunnelProbeTimeout = 15 * time.Second
)

var (
	tunnelNoNetTimeout       = time.Time{}
	tunnelImmediateNetCancel = time.Unix(1, 0)
)

// up starts a local listener and relays accepted connections to the remote host.
func (r *tunnelRelay) up(ctx context.Context) error {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, r.connectionType+"4", r.localAddr)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer func() {
		stop()
		l.Close()
	}()

	log.G(ctx).Info().Str("from", l.Addr().String()).Str("to", r.nameAddr).Msg("tunnelling")
	log.G(ctx).Debug().Str("via", r.remoteAddr).Msg("tunnelling")

	// Track every accepted connection's handler goroutine so this function
	// only returns once they've all drained (they are ctx-aware and close
	// promptly on cancellation; see tunnelConnection.handle).
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accepting incoming connection: %w", err)
		}
		c := &tunnelConnection{relay: r, conn: conn}
		wg.Go(func() {
			c.handle(ctx, []byte(r.auth), r.name, r.nameAddr)
		})
	}
}

// controlUp dials the remote control port until the tunnel service takes it,
// signals ready, then sends periodic heartbeats to keep the tunnel service
// alive.
func (r *tunnelRelay) controlUp(ctx context.Context, probe *tunnelRelay, ready chan struct{}) error {
	readyCtx, cancel := context.WithTimeoutCause(ctx, tunnelReadyTimeout,
		fmt.Errorf("the tunnel service did not take the control connection in %s", tunnelReadyTimeout))
	defer cancel()
	b := backoff.NewExponentialBackOff()
	b.InitialInterval = 100 * time.Millisecond
	b.MaxInterval = time.Second
	rc, err := backoff.Retry(readyCtx, func() (net.Conn, error) {
		conn, err := r.dialRemote(readyCtx)
		if err != nil {
			return nil, backoff.Permanent(err)
		}
		// Send auth and initial heartbeat. A lost connection shows in the probe.
		_, _ = io.CopyN(conn, bytes.NewReader([]byte(r.auth+tunnelHeartbeat)), int64(len(r.auth)+len(tunnelHeartbeat)))
		ok, err := probe.answers(readyCtx)
		if ok {
			return conn, nil
		}
		conn.Close()
		if err != nil {
			return nil, backoff.Permanent(err)
		}
		log.G(ctx).Debug().Msg("the tunnel service is not ready yet, retrying")
		return nil, errors.New("the tunnel service did not answer")
	}, backoff.WithBackOff(b))
	if err != nil {
		return cmp.Or(context.Cause(readyCtx), err)
	}
	stop := context.AfterFunc(ctx, func() { rc.Close() })
	defer func() {
		stop()
		rc.Close()
	}()

	ready <- struct{}{} // signal that the control connection is established

	// Send a heartbeat every minute to keep the connection alive.
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Minute):
		}
		_, err := io.CopyN(rc, bytes.NewReader([]byte(tunnelHeartbeat)), int64(len(tunnelHeartbeat)))
		if err != nil {
			return err
		}
	}
}

// answers tells whether the tunnel service answers a connection to r with its
// 2-byte status. The service then connects to the target, and closes that
// connection with this one.
func (r *tunnelRelay) answers(ctx context.Context) (bool, error) {
	rc, err := r.dialRemote(ctx)
	if err != nil {
		return false, err
	}
	stop := context.AfterFunc(ctx, func() { rc.Close() })
	defer func() {
		stop()
		rc.Close()
	}()

	_ = rc.SetDeadline(time.Now().Add(tunnelProbeTimeout))
	if _, err := rc.Write([]byte(r.auth)); err != nil {
		return false, nil
	}
	_, err = io.ReadFull(rc, make([]byte, 2))
	return err == nil, nil
}

func (r *tunnelRelay) dialRemote(ctx context.Context) (net.Conn, error) {
	var d tls.Dialer
	d.Config = &tls.Config{
		InsecureSkipVerify: r.insecure, //nolint:gosec // insecure connections are allowed if wanted
	}
	return d.DialContext(ctx, "tcp4", r.remoteAddr)
}
