// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package funcs

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/streaming/pkg/httpstream"
)

// NewPortForwardDialer bounds the WebSocket upgrade with a startup deadline.
// Once the upgrade completes, the caller owns the established tunnel's lifetime.
func NewPortForwardDialer(ctx context.Context, config *rest.Config, endpoint *url.URL, startupTimeout time.Duration) (httpstream.Dialer, error) {
	bounded := rest.CopyConfig(config)
	bounded.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return portForwardRoundTripper(func(request *http.Request) (*http.Response, error) {
			startupCtx, cancel := context.WithTimeout(ctx, startupTimeout)
			defer cancel()
			return next.RoundTrip(request.WithContext(startupCtx))
		})
	})
	return portforward.NewSPDYOverWebsocketDialerForStreaming(endpoint, bounded)
}

type portForwardRoundTripper func(*http.Request) (*http.Response, error)

func (rt portForwardRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return rt(request)
}
