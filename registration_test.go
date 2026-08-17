package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kit/log"
)

type registrationRoundTrip func(*http.Request) (*http.Response, error)

func (f registrationRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPostPrometheusRegistration(t *testing.T) {
	var payload registrationPayload
	client := &http.Client{Transport: registrationRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost {
			t.Errorf("method=%s", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: http.StatusNoContent, Status: "204 No Content", Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	if err := postPrometheusRegistration(context.Background(), "http://127.0.0.1:8080/register", client); err != nil {
		t.Fatal(err)
	}
	if payload.AppID != "com.ugreen.node_exporter" || payload.Port != 9100 || payload.MetricsPath != "/metrics" || payload.MetricsURL == "" {
		t.Fatalf("payload=%+v", payload)
	}
}

func TestPrometheusRegistrationRetriesUntilSuccess(t *testing.T) {
	var attempts atomic.Int32
	client := &http.Client{Transport: registrationRoundTrip(func(r *http.Request) (*http.Response, error) {
		status := http.StatusServiceUnavailable
		if attempts.Add(1) >= 3 {
			status = http.StatusOK
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	runPrometheusRegistration(context.Background(), "http://127.0.0.1:8080/register", time.Millisecond, 10, client, log.NewNopLogger())
	if attempts.Load() != 3 {
		t.Fatalf("attempts=%d", attempts.Load())
	}
}
