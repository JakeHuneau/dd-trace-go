// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package profiler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DataDog/dd-trace-go/v2/internal/telemetry"
	"github.com/DataDog/dd-trace-go/v2/internal/telemetry/telemetrytest"
	"github.com/DataDog/dd-trace-go/v2/internal/traceprof"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pprofile/pprofileotlp"
)

func TestOTLPProfiler(t *testing.T) {
	t.Setenv("OTEL_PROFILES_EXPORTER", "otlp")
	t.Setenv("DD_PROFILING_ENABLED", "true")
	t.Setenv("DD_PROFILING_EXECUTION_TRACE_ENABLED", "true")
	t.Setenv("DD_PROFILING_DELTA", "true")
	t.Setenv("DD_PROFILING_ENDPOINT_COUNT_ENABLED", "true")
	t.Setenv("DD_API_KEY", strings.Repeat("a", 32))
	t.Setenv("DD_PROFILING_AGENTLESS", "false")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "team=color%2Cshape,service.name=otel-service,service.instance.id=instance")
	t.Setenv("DD_TAGS", "team:billing,tag:value")
	t.Setenv("OTEL_EXPORTER_OTLP_PROFILES_HEADERS", "X-Tenant=some%20tenant,Content-Encoding=gzip")

	// Use the Collector's decoder on the receiving side, independently of
	// how the profiler produces the request.
	requests := make(chan pprofileotlp.ExportRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Ignore any separate instrumentation telemetry requests.
		if r.URL.Path != "/custom" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "keep=yes", r.URL.RawQuery)
		assert.Equal(t, "application/x-protobuf", r.Header.Get("Content-Type"))
		assert.NotContains(t, r.Header, "Content-Encoding")
		assert.Equal(t, "some tenant", r.Header.Get("X-Tenant"))
		assert.Empty(t, r.Header.Get("DD-API-KEY"))
		assert.Empty(t, r.Header.Get(headerEVPOrigin))
		data, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		req := pprofileotlp.NewExportRequest()
		if assert.NoError(t, req.UnmarshalProto(data)) {
			select {
			case requests <- req:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_PROFILES_ENDPOINT", server.URL+"/custom?keep=yes")
	p, err := newProfiler(WithService("checkout"), WithPeriod(250*time.Millisecond), CPUDuration(200*time.Millisecond),
		WithUDS("/not-used.sock"), WithProfileTypes(CPUProfile, HeapProfile, BlockProfile),
		WithCustomProfilerLabelKeys("secret"), WithLogStartup(false))
	require.NoError(t, err)
	assert.ElementsMatch(t, []ProfileType{CPUProfile, HeapProfile}, p.enabledProfileTypes())
	assert.False(t, p.cfg.traceConfig.Enabled)
	assert.False(t, p.cfg.endpointCountEnabled)
	assert.True(t, p.cfg.deltaProfiles)
	assert.Empty(t, p.cfg.customProfilerLabels)
	telemetryClient, _ := telemetrytest.NewCapturingClient(t)
	defer telemetry.MockClient(telemetryClient)()
	p.run()
	defer p.stop()
	select {
	case req := <-requests:
		data := req.Profiles()
		strings := data.Dictionary().StringTable()
		rsrc := data.ResourceProfiles().At(0)
		attrs := rsrc.Resource().Attributes().AsRaw()
		assert.Equal(t, "checkout", attrs["service.name"])
		assert.Equal(t, "billing", attrs["team"])
		assert.Equal(t, "value", attrs["tag"])
		assert.Equal(t, "instance", attrs["service.instance.id"])
		var types []string
		for i := 0; i < rsrc.ScopeProfiles().Len(); i++ {
			profiles := rsrc.ScopeProfiles().At(i).Profiles()
			for j := 0; j < profiles.Len(); j++ {
				p := profiles.At(j)
				types = append(types, strings.At(int(p.SampleType().TypeStrindex())))
				assert.NotZero(t, p.Time())
			}
		}
		assert.ElementsMatch(t, []string{"cpu-samples", "cpu-time", "alloc-samples", "alloc-size", "heap-live-samples", "heap-live-size"}, types)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for OTLP profiles")
	}
}

func TestOTLPHeapDeltas(t *testing.T) {
	t.Setenv("OTEL_PROFILES_EXPORTER", "otlp")
	t.Setenv("DD_PROFILING_AGENTLESS", "false")
	t.Setenv("DD_PROFILING_DELTA", "true")
	start := time.Unix(100, 0)
	first := textProfile{Time: start, Text: `
alloc_objects/count alloc_space/bytes inuse_objects/count inuse_space/bytes
main 3 6 2 4
`}.Protobuf()
	second := textProfile{Time: start.Add(time.Minute), Text: `
alloc_objects/count alloc_space/bytes inuse_objects/count inuse_space/bytes
main 8 16 1 2
`}.Protobuf()

	for _, tc := range []struct {
		name  string
		delta bool
		want  map[string]int64
	}{
		{
			name:  "enabled",
			delta: true,
			want:  map[string]int64{"alloc-samples": 5, "alloc-size": 10, "heap-live-samples": 1, "heap-live-size": 2},
		},
		{
			name: "disabled",
			want: map[string]int64{"alloc-samples": 8, "alloc-size": 16, "heap-live-samples": 1, "heap-live-size": 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := newProfiler(WithProfileTypes(HeapProfile), WithPeriod(time.Millisecond), WithDeltaProfiles(tc.delta))
			require.NoError(t, err)
			t.Cleanup(func() { testLookupProfile = nil })
			for i, snapshot := range [][]byte{first, second} {
				testLookupProfile = func(name string, w io.Writer, _ int) error {
					require.Equal(t, "heap", name)
					_, err := w.Write(snapshot)
					return err
				}
				profiles, err := p.runProfile(HeapProfile)
				require.NoError(t, err)
				payload, err := p.prepareUpload(batch{profiles: profiles})
				require.NoError(t, err)
				require.NotNil(t, payload)

				req := pprofileotlp.NewExportRequest()
				require.NoError(t, req.UnmarshalProto(payload.body))
				data := req.Profiles()
				table := data.Dictionary().StringTable()
				got := make(map[string]int64)
				for _, profile := range data.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles().All() {
					require.Equal(t, 1, profile.Samples().Len())
					values := profile.Samples().At(0).Values()
					require.Equal(t, 1, values.Len())
					got[table.At(int(profile.SampleType().TypeStrindex()))] = values.At(0)
				}
				want := tc.want
				if i == 0 {
					// The existing delta path emits the first snapshot as-is.
					want = map[string]int64{"alloc-samples": 3, "alloc-size": 6, "heap-live-samples": 2, "heap-live-size": 4}
				}
				assert.Equal(t, want, got)
			}
		})
	}
}

func TestOTLPResource(t *testing.T) {
	t.Setenv("OTEL_PROFILES_EXPORTER", "otlp")
	t.Setenv("DD_SERVICE", "")
	t.Setenv("DD_ENV", "prod")
	t.Setenv("DD_VERSION", "")
	t.Setenv("DD_TAGS", "service:dd-tag,env:dd-tag,version:1.2.3")
	t.Setenv("OTEL_SERVICE_NAME", "otel-var")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "service.name=otel-tag,service.version=9,deployment.environment=legacy,team=a%2Cb+plus,host.name=otel-host")
	cfg, err := defaultConfig()
	require.NoError(t, err)
	attrs := otlpResource(cfg)
	assert.Equal(t, "dd-tag", attrs["service.name"])
	assert.Equal(t, "prod", attrs["deployment.environment.name"])
	assert.Equal(t, "1.2.3", attrs["service.version"])
	assert.Equal(t, "a,b+plus", attrs["team"])
	assert.Equal(t, "otel-host", attrs["host.name"])
	assert.Equal(t, int64(os.Getpid()), attrs["process.pid"])
	assert.NotContains(t, attrs, "deployment.environment")
	assert.NotContains(t, attrs, "env")
	assert.NotContains(t, attrs, "version")

	cfg.otlpTags = nil
	cfg.env = ""
	attrs = otlpResource(cfg)
	assert.Equal(t, "otel-var", attrs["service.name"])
	assert.Equal(t, "legacy", attrs["deployment.environment.name"])
	WithService("with-option")(cfg)
	WithHostname("custom-host")(cfg)
	attrs = otlpResource(cfg)
	assert.Equal(t, "with-option", attrs["service.name"])
	assert.Equal(t, "custom-host", attrs["host.name"])
}

func TestOTLPHTTPStatus(t *testing.T) {
	for _, tc := range []struct {
		status    int
		retriable bool
	}{
		{200, false}, {202, false}, {302, false}, {400, false}, {401, false}, {404, false}, {405, false}, {429, true},
		{500, false}, {502, true}, {503, true}, {504, true},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			e := &otlpProfileExporter{endpoint: server.URL, client: *server.Client()}
			err := e.send(t.Context(), nil)
			if tc.status == http.StatusOK {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, fmt.Sprintf("HTTP %d", tc.status))
			if tc.status == http.StatusNotFound || tc.status == http.StatusMethodNotAllowed {
				assert.ErrorIs(t, err, errOTLPProfilesUnsupported)
			} else {
				assert.NotErrorIs(t, err, errOTLPProfilesUnsupported)
			}
			var retry *retriableError
			if tc.retriable {
				require.ErrorAs(t, err, &retry)
				require.NotNil(t, retry.retryAfter)
				assert.Zero(t, *retry.retryAfter)
			} else {
				assert.NotErrorAs(t, err, &retry)
			}
		})
	}
}

func TestOTLPUnsupportedEndpointStopsProfiler(t *testing.T) {
	t.Setenv("OTEL_PROFILES_EXPORTER", "otlp")
	t.Setenv("DD_PROFILING_ENABLED", "true")
	t.Setenv("DD_PROFILING_AGENTLESS", "false")
	t.Setenv("DD_PROFILING_FLUSH_ON_EXIT", "true")
	telemetryClient, _ := telemetrytest.NewCapturingClient(t)
	defer telemetry.MockClient(telemetryClient)()

	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var attempts atomic.Int32
			var accept atomic.Bool
			firstResponse := make(chan struct{})
			release := sync.OnceFunc(func() { close(firstResponse) })
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				<-firstResponse
				if !accept.Load() {
					w.WriteHeader(status)
				}
			}))
			defer server.Close()
			t.Setenv("OTEL_EXPORTER_OTLP_PROFILES_ENDPOINT", server.URL)
			opts := []Option{WithProfileTypes(HeapProfile), WithPeriod(10 * time.Millisecond), WithLogStartup(false)}
			require.NoError(t, Start(opts...))
			defer Stop()
			defer release()
			p := activeProfiler

			// Ensure there is another batch to drop before rejecting the first one.
			require.Eventually(t, func() bool { return attempts.Load() == 1 && len(p.out) > 0 }, 5*time.Second, time.Millisecond)
			release()
			done := make(chan struct{})
			go func() {
				p.wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("profiler did not stop after rejection")
			}
			assert.EqualValues(t, 1, attempts.Load(), "do not retry or flush queued profiles")
			assert.Empty(t, p.out)
			assert.False(t, traceprof.ProfilerEnabled())

			// A new Start should try again after the endpoint is fixed.
			accept.Store(true)
			require.NoError(t, Start(opts...))
			require.Eventually(t, func() bool { return attempts.Load() > 1 }, 5*time.Second, time.Millisecond)
			assert.True(t, traceprof.ProfilerEnabled())
		})
	}
}

func TestOTLPRejectsAgentlessMode(t *testing.T) {
	t.Setenv("OTEL_PROFILES_EXPORTER", "otlp")
	t.Setenv("DD_PROFILING_AGENTLESS", "true")
	t.Setenv("DD_API_KEY", "")
	for _, endpoint := range []string{"", "https://collector.example/profiles"} {
		t.Setenv("OTEL_EXPORTER_OTLP_PROFILES_ENDPOINT", endpoint)
		err := Start(WithLogStartup(false))
		Stop()
		require.ErrorContains(t, err, "DD_PROFILING_AGENTLESS=true is not supported with OTEL_PROFILES_EXPORTER=otlp")
	}
}

func TestOTLPRequiresOptIn(t *testing.T) {
	t.Setenv("OTEL_PROFILES_EXPORTER", "")
	t.Setenv("DD_PROFILING_AGENTLESS", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_PROFILES_ENDPOINT", "https://collector.example/profiles")
	p, err := newProfiler(WithAgentAddr("agent.example:8126"))
	require.NoError(t, err)
	assert.Equal(t, "http://agent.example:8126/profiling/v1/input", p.cfg.targetURL)
	assert.Contains(t, p.cfg.types, MetricsProfile)
}

func newOTLPTestUpload(t *testing.T, server *httptest.Server) (*profiler, batch) {
	t.Helper()
	t.Setenv("OTEL_PROFILES_EXPORTER", "otlp")
	t.Setenv("DD_PROFILING_AGENTLESS", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_PROFILES_ENDPOINT", server.URL)
	p, err := newProfiler(WithHTTPClient(server.Client()), WithLogStartup(false))
	require.NoError(t, err)
	data, err := os.ReadFile("internal/pprofutils/test-fixtures/pprof.samples.cpu.001.pb.gz")
	require.NoError(t, err)
	return p, batch{profiles: []*profile{{pt: CPUProfile, data: data}}}
}

func TestOTLPRetryReusesBody(t *testing.T) {
	bodies := make(chan []byte, maxRetries)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if n := attempts.Add(1); n <= maxRetries {
			bodies <- body
			if n == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}
	}))
	defer server.Close()
	p, bat := newOTLPTestUpload(t, server)
	require.NoError(t, p.upload(bat))
	require.EqualValues(t, 2, attempts.Load())
	first, second := <-bodies, <-bodies
	require.NotEmpty(t, first)
	assert.Equal(t, first, second)
}

func TestOTLPPartialSuccess(t *testing.T) {
	resp := pprofileotlp.NewExportResponse()
	resp.PartialSuccess().SetRejectedProfiles(1)
	resp.PartialSuccess().SetErrorMessage("invalid profile")
	wire, err := resp.MarshalProto()
	require.NoError(t, err)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(wire)
	}))
	defer server.Close()
	p, bat := newOTLPTestUpload(t, server)
	require.ErrorContains(t, p.upload(bat), "rejected 1 profiles")
	assert.EqualValues(t, 1, attempts.Load())
}

func TestOTLPRetryAfter(t *testing.T) {
	now := time.Date(2026, 3, 28, 0, 0, 0, 0, time.UTC)
	delay := otlpRetryAfter(now.Add(3*time.Second).Format(http.TimeFormat), now)
	require.NotNil(t, delay)
	assert.Equal(t, 3*time.Second, *delay)
	assert.Nil(t, otlpRetryAfter("invalid", now))
}
