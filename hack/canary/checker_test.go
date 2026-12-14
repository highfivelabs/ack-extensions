// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProbeRequiresFreshValueOnSameVolume(t *testing.T) {
	for _, mode := range []string{"applied", "false success", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			current := observation{id: "vol-original", value: "previous"}
			var desired string
			patches := 0
			p := probe{
				interval: time.Millisecond,
				read: func(_ context.Context, id string) (observation, error) {
					if desired != "" && id != "vol-original" {
						t.Fatalf("lookup after patch used ID %q", id)
					}
					return current, nil
				},
				patch: func(_ context.Context, value string) error {
					patches++
					desired = value
					switch mode {
					case "applied":
						current.value = desired
					case "replacement":
						current = observation{id: "vol-replacement", value: desired}
					}
					return nil // The Kubernetes write succeeded in all three cases.
				},
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			err := p.check(ctx)
			if (err == nil) != (mode == "applied") {
				t.Fatalf("check returned %v for %s", err, mode)
			}
			if patches != 1 || desired == "" || desired == "previous" {
				t.Fatalf("patches=%d desired=%q", patches, desired)
			}
		})
	}
}

func TestWebhookAndMetricReportSameResult(t *testing.T) {
	var calls int
	handler := newChecker(func(context.Context) error {
		calls++
		if calls == 1 {
			return fmt.Errorf("moto kept the old tag")
		}
		return nil
	}, time.Second)
	metrics := httptest.NewRecorder()
	handler.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if strings.Contains(metrics.Body.String(), "ack_canary_probe_success{") {
		t.Fatal("published a result before running a check")
	}
	for _, want := range []struct{ status, metric int }{
		{http.StatusServiceUnavailable, 0},
		{http.StatusOK, 1},
	} {
		webhook := httptest.NewRecorder()
		handler.ServeHTTP(webhook, httptest.NewRequest(http.MethodPost, "/check",
			strings.NewReader(`{"name":"ack-ec2","namespace":"ack-canary-system","checksum":"candidate"}`)))
		if webhook.Code != want.status {
			t.Fatalf("webhook returned %d, want %d", webhook.Code, want.status)
		}
		metrics := httptest.NewRecorder()
		handler.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		line := fmt.Sprintf(`ack_canary_probe_success{kind="Volume"} %d`, want.metric)
		if !strings.Contains(metrics.Body.String(), line+"\n") {
			t.Fatalf("metrics did not include %q: %s", line, metrics.Body.String())
		}
	}
}
