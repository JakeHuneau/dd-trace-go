// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package pprof2otlp

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/DataDog/dd-trace-go/v2/internal/traceprof"
	"github.com/DataDog/dd-trace-go/v2/profiler/internal/pproflite"
	"github.com/google/pprof/profile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pprofile/pprofileotlp"
)

func TestEncodeSampleLinks(t *testing.T) {
	const (
		traceA = "0123456789abcdef1023456789abcdef"
		traceB = "fedcba98765432101023456789abcdef" // differs only in the upper 64 bits
		spanA  = "72623859790382856"
		spanB  = "18446744073709551615"
	)
	labels := func(trace, span string) map[string][]string {
		return map[string][]string{traceprof.TraceID: {trace}, traceprof.SpanID: {span}, "custom": {"not exported"}}
	}
	loc := &profile.Location{ID: 1, Address: 42}
	cpu := &profile.Profile{
		SampleType: []*profile.ValueType{{Type: "samples", Unit: "count"}, {Type: "cpu", Unit: "nanoseconds"}},
		Location:   []*profile.Location{loc},
	}
	for i, set := range []map[string][]string{
		labels(traceA, spanA),
		labels(traceA, spanA),
		labels(traceB, spanA),
		labels(traceA, spanB),
		nil,
		{traceprof.TraceID: {traceA}},
		{traceprof.SpanID: {spanA}},
		{traceprof.TraceID: {traceA, traceB}, traceprof.SpanID: {spanA}},
		{traceprof.TraceID: {traceA}, traceprof.SpanID: {spanA, spanB}},
		labels("0123456789abcdef", spanA),
		labels("0123456789abcdef1023456789abcdez", spanA),
		labels("00000000000000000000000000000000", spanA),
		labels(traceA, "0"),
		labels(traceA, "18446744073709551616"),
	} {
		cpu.Sample = append(cpu.Sample, &profile.Sample{Location: []*profile.Location{loc}, Label: set, Value: []int64{int64(i + 1), int64(i+1) * 10}})
	}
	heap := &profile.Profile{
		SampleType: []*profile.ValueType{{Type: "inuse_space", Unit: "bytes"}},
		Location:   []*profile.Location{loc},
		Sample: []*profile.Sample{
			{Location: []*profile.Location{loc}, Label: labels(traceA, spanA), Value: []int64{100}},
			{Location: []*profile.Location{loc}, Value: []int64{200}},
		},
	}
	var cpuPayload, heapPayload bytes.Buffer
	require.NoError(t, cpu.Write(&cpuPayload))
	require.NoError(t, heap.Write(&heapPayload))
	var encoder Encoder
	wire, err := encoder.Encode([][]byte{cpuPayload.Bytes(), heapPayload.Bytes()}, nil, "dd-trace-go", "test")
	require.NoError(t, err)
	req := pprofileotlp.NewExportRequest()
	require.NoError(t, req.UnmarshalProto(wire))
	data := req.Profiles()
	links := data.Dictionary().LinkTable()
	require.Equal(t, 4, links.Len(), "same pair should reuse the same dictionary entry")
	for i, want := range []struct{ trace, span string }{
		{traceA, "0102030405060708"},
		{traceB, "0102030405060708"},
		{traceA, "ffffffffffffffff"},
	} {
		link := links.At(i + 1)
		trace, span := link.TraceID(), link.SpanID()
		assert.Equal(t, want.trace, hex.EncodeToString(trace[:]))
		assert.Equal(t, want.span, hex.EncodeToString(span[:]))
	}

	scopes := data.ResourceProfiles().At(0).ScopeProfiles()
	require.Equal(t, 2, scopes.Len())
	profiles := scopes.At(0).Profiles()
	require.Equal(t, 2, profiles.Len())
	for col := 0; col < profiles.Len(); col++ {
		samples := profiles.At(col).Samples()
		require.Equal(t, 4, samples.Len(), "same stack with different links must remain separate")
		for row, want := range []struct {
			link   int32
			values []int64
		}{
			{1, []int64{1, 2}}, {2, []int64{3}}, {3, []int64{4}}, {0, []int64{95}},
		} {
			if col == 1 {
				for i := range want.values {
					want.values[i] *= 10
				}
			}
			sample := samples.At(row)
			assert.Equal(t, want.link, sample.LinkIndex())
			assert.EqualValues(t, 1, sample.StackIndex())
			assert.Equal(t, want.values, sample.Values().AsRaw())
			assert.Zero(t, sample.AttributeIndices().Len())
		}
	}
	heapSamples := scopes.At(1).Profiles().At(0).Samples()
	require.Equal(t, 1, heapSamples.Len())
	assert.Zero(t, heapSamples.At(0).LinkIndex(), "heap samples must not be linked")
	assert.Equal(t, []int64{100, 200}, heapSamples.At(0).Values().AsRaw(), "heap values must not be summed")
}

func TestEncodeValidatesOnlyCPUSampleLabels(t *testing.T) {
	for _, tc := range []struct {
		name, typ, unit string
		wantError       bool
	}{
		{"heap", "inuse_space", "bytes", false},
		{"CPU", "cpu", "nanoseconds", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw bytes.Buffer
			pprof := pproflite.NewEncoder(&raw)
			for _, s := range []string{"", tc.typ, tc.unit, "custom"} {
				require.NoError(t, pprof.Encode(&pproflite.StringTable{Value: []byte(s)}))
			}
			require.NoError(t, pprof.Encode(&pproflite.SampleType{ValueType: pproflite.ValueType{Type: 1, Unit: 2}}))
			require.NoError(t, pprof.Encode(&pproflite.Sample{
				Value: []int64{1}, Label: []pproflite.Label{{Key: 3, Str: 99}},
			}))
			var encoder Encoder
			wire, err := encoder.Encode([][]byte{raw.Bytes()}, nil, "test", "")
			if tc.wantError {
				require.ErrorContains(t, err, "invalid sample label string index")
				require.Nil(t, wire)
				return
			}
			require.NoError(t, err)
			req := pprofileotlp.NewExportRequest()
			require.NoError(t, req.UnmarshalProto(wire))
			profiles := req.Profiles().ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles()
			samples := profiles.At(0).Samples()
			require.Equal(t, 1, samples.Len())
			assert.Zero(t, samples.At(0).LinkIndex())
			assert.Equal(t, []int64{1}, samples.At(0).Values().AsRaw())
		})
	}
}
