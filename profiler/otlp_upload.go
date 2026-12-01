// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package profiler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	internalconfig "github.com/DataDog/dd-trace-go/v2/internal/config"
	"github.com/DataDog/dd-trace-go/v2/internal/log"
	"github.com/DataDog/dd-trace-go/v2/internal/version"
	"github.com/DataDog/dd-trace-go/v2/profiler/internal/otlp"
	"github.com/DataDog/dd-trace-go/v2/profiler/internal/pprof2otlp"
)

var errOTLPProfilesUnsupported = errors.New("endpoint does not support OTLP/HTTP profiles")

type otlpProfileExporter struct {
	endpoint string
	headers  http.Header
	client   http.Client
	resource map[string]any
	encoder  pprof2otlp.Encoder
}

func configureOTLPProfiles(cfg *config) (*otlpProfileExporter, error) {
	if cfg.agentless {
		return nil, errors.New("DD_PROFILING_AGENTLESS=true is not supported with OTEL_PROFILES_EXPORTER=otlp")
	}
	for pt := range cfg.types {
		if pt != CPUProfile && pt != HeapProfile {
			delete(cfg.types, pt)
		}
	}
	if cfg.enabled && len(cfg.types) == 0 {
		return nil, errors.New("OTLP profiling requires CPUProfile or HeapProfile")
	}
	cfg.traceConfig.Enabled = false
	cfg.endpointCountEnabled = false
	cfg.customProfilerLabels = nil
	// The OTLP converter accepts gzip pprof, not the native exporter's
	// default zstd format.
	cfg.compressionConfig = "legacy"

	endpoint, configuredHeaders := internalconfig.OTLPProfilesHTTPConfig(cfg.rawAgentURL)
	cfg.targetURL = endpoint
	headers := make(http.Header)
	for k, v := range configuredHeaders {
		headers.Set(k, v)
	}
	headers.Set("Content-Type", internalconfig.OTLPContentTypeHeader)
	// The collector handles compression for onward uploads.
	headers.Del("Content-Encoding")
	if headers.Get("User-Agent") == "" {
		headers.Set("User-Agent", "dd-trace-go/"+version.Tag)
	}
	client := *cfg.otlpHTTPClient
	// Don't forward exporter headers (which may contain credentials) to a redirect.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &otlpProfileExporter{endpoint: endpoint, headers: headers, client: client, resource: otlpResource(cfg)}, nil
}

func (e *otlpProfileExporter) prepare(bat batch) (*preparedUpload, error) {
	payloads := make([][]byte, 0, len(bat.profiles))
	for _, p := range bat.profiles {
		if p.pt == CPUProfile || p.pt == HeapProfile {
			payloads = append(payloads, p.data)
		}
	}
	if len(payloads) == 0 {
		return nil, nil
	}
	wire, err := e.encoder.Encode(payloads, e.resource, "github.com/DataDog/dd-trace-go/v2/profiler", version.Tag)
	if err != nil {
		return nil, err
	}
	return &preparedUpload{body: wire}, nil
}

func (e *otlpProfileExporter) send(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid OTLP profiles request URL")
	}
	req.Header = e.headers.Clone()
	resp, err := e.client.Do(req)
	if err != nil {
		// net/http includes the endpoint in *url.Error; it may carry secrets.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return &retriableError{err: err}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return readOTLPProfilesResponse(resp.Body)
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return fmt.Errorf("%w (HTTP %d)", errOTLPProfilesUnsupported, resp.StatusCode)
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &retriableError{
			err:        fmt.Errorf("OTLP profiles endpoint returned HTTP %d", resp.StatusCode),
			retryAfter: otlpRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
	default:
		return fmt.Errorf("OTLP profiles endpoint returned HTTP %d", resp.StatusCode)
	}
}

func readOTLPProfilesResponse(body io.Reader) error {
	// ExportProfilesServiceResponse is empty on full success and only carries
	// a count and message on partial success. Bound the latter.
	const maxResponseSize = 64 << 10
	data, err := io.ReadAll(io.LimitReader(body, maxResponseSize+1))
	if err != nil {
		return fmt.Errorf("read OTLP profiles response: %w", err)
	}
	if len(data) > maxResponseSize {
		return errors.New("OTLP profiles response too large")
	}
	result, err := otlp.DecodeResponse(data)
	if err != nil {
		return errors.New("invalid OTLP profiles response")
	}
	if result.RejectedProfiles != 0 {
		return fmt.Errorf("OTLP endpoint rejected %d profiles", result.RejectedProfiles)
	}
	if result.HasMessage {
		log.Warn("OTLP profiles endpoint returned a warning with no rejected profiles.")
	}
	return nil
}

func otlpRetryAfter(value string, now time.Time) *time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		wait := time.Duration(min(seconds, uint64((1<<63-1)/time.Second))) * time.Second
		return &wait
	}
	if when, err := http.ParseTime(value); err == nil {
		wait := max(when.Sub(now), 0)
		return &wait
	}
	return nil
}
