// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package funcs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestPortForwardStartupDeadline(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	dialer, err := NewPortForwardDialer(t.Context(), &rest.Config{}, endpoint, 100*time.Millisecond)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		connection, _, err := dialer.Dial("portforward.k8s.io")
		if connection != nil {
			assert.NoError(t, connection.Close())
		}
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err, "a stalled upgrade must stop at its startup deadline")
	case <-time.After(3 * time.Second):
		t.Fatal("port-forward dial outlived its startup deadline")
	}
}

func TestPortForwardStartupDeadlinePreservesTunnel(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{Subprotocols: websocket.Subprotocols(r)}
		connection, err := upgrader.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { assert.NoError(t, connection.Close()) }()
		<-release
	}))
	defer server.Close()
	defer close(release)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dialer, err := NewPortForwardDialer(ctx, &rest.Config{}, endpoint, 500*time.Millisecond)
	require.NoError(t, err)
	connection, _, err := dialer.Dial("portforward.k8s.io")
	require.NoError(t, err)
	defer func() { assert.NoError(t, connection.Close()) }()
	cancel()
	select {
	case <-connection.CloseChan():
		t.Fatal("startup cancellation closed an established tunnel")
	case <-time.After(time.Second):
	}
}
