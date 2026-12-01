// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package pprof2otlp

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/pprof/profile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pprofile/pprofileotlp"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestEncode(t *testing.T) {
	m := &profile.Mapping{ID: 41, File: "/test/app", BuildID: "abcdef", Start: 100, Limit: 200, Offset: 8, HasFunctions: true}
	f := &profile.Function{ID: 52, Name: "main.foo", SystemName: "foo", Filename: "main.go", StartLine: 10}
	leaf := &profile.Location{ID: 63, Mapping: m, Address: 104, Line: []profile.Line{{Function: f, Line: 13}, {Function: f, Line: 18}}}
	external := &profile.Function{ID: 53, Name: "runtime._ExternalCode", Filename: "runtime/proc.go"}
	root := &profile.Location{ID: 74, Address: 300, Line: []profile.Line{{Function: external}}}
	unknown := &profile.Location{ID: 75, Address: 400}
	p := &profile.Profile{
		SampleType:        []*profile.ValueType{{Type: "samples", Unit: "count"}, {Type: "cpu", Unit: "nanoseconds"}},
		DefaultSampleType: "cpu",
		TimeNanos:         123, DurationNanos: 456, PeriodType: &profile.ValueType{Type: "cpu", Unit: "nanoseconds"}, Period: 10,
		Mapping: []*profile.Mapping{m}, Function: []*profile.Function{f, external}, Location: []*profile.Location{leaf, root, unknown},
		Sample: []*profile.Sample{
			{Location: []*profile.Location{leaf, unknown, root}, Value: []int64{1, 10}, Label: map[string][]string{"private": {"value"}}},
			{Location: []*profile.Location{leaf, unknown, root}, Value: []int64{2, 20}},
		},
	}
	var buf bytes.Buffer
	require.NoError(t, p.Write(&buf))
	attrs := map[string]any{"service.name": "cart", "process.pid": int64(123)}
	var encoder Encoder
	wire, err := encoder.Encode([][]byte{buf.Bytes()}, attrs, "dd-trace-go", "test")
	require.NoError(t, err)
	req := pprofileotlp.NewExportRequest()
	require.NoError(t, req.UnmarshalProto(wire))
	d := req.Profiles().Dictionary()
	rp := req.Profiles().ResourceProfiles().At(0)
	service, ok := rp.Resource().Attributes().Get("service.name")
	require.True(t, ok)
	assert.Equal(t, "cart", service.Str())
	pid, ok := rp.Resource().Attributes().Get("process.pid")
	require.True(t, ok)
	assert.Equal(t, int64(123), pid.Int())
	sp := rp.ScopeProfiles().At(0)
	assert.Equal(t, "dd-trace-go", sp.Scope().Name())
	require.Equal(t, 2, sp.Profiles().Len())
	defaultType, ok := sp.Scope().Attributes().Get("pprof.scope.default_sample_type")
	require.True(t, ok)
	assert.Equal(t, "cpu-time", defaultType.Str())
	assert.Empty(t, d.StringTable().At(0))
	assert.Zero(t, d.LocationTable().At(0).Address())
	assert.Zero(t, d.MappingTable().At(0).MemoryStart())
	assert.Zero(t, d.FunctionTable().At(0).NameStrindex())
	assert.True(t, d.LinkTable().At(0).TraceID().IsEmpty())
	assert.Zero(t, d.AttributeTable().At(0).KeyStrindex())
	assert.Zero(t, d.StackTable().At(0).LocationIndices().Len())
	require.Equal(t, 2, d.StackTable().Len(), "stack shared by all samples and columns")
	for i, want := range []string{"cpu-samples", "cpu-time"} {
		out := sp.Profiles().At(i)
		assert.Equal(t, want, d.StringTable().At(int(out.SampleType().TypeStrindex())))
		assert.Equal(t, p.SampleType[i].Unit, d.StringTable().At(int(out.SampleType().UnitStrindex())))
		assert.EqualValues(t, 123, out.Time())
		assert.EqualValues(t, 456, out.DurationNano())
		assert.EqualValues(t, 10, out.Period())
		assert.Equal(t, "cpu", d.StringTable().At(int(out.PeriodType().TypeStrindex())))
		require.Equal(t, 1, out.Samples().Len())
		s := out.Samples().At(0)
		assert.Equal(t, []int64{p.Sample[0].Value[i] + p.Sample[1].Value[i]}, s.Values().AsRaw())
		assert.EqualValues(t, 1, s.StackIndex())
		assert.Zero(t, s.AttributeIndices().Len())
	}
	stack := d.StackTable().At(1).LocationIndices()
	require.Equal(t, 3, stack.Len())
	loc := d.LocationTable().At(int(stack.At(0)))
	assert.EqualValues(t, 104, loc.Address())
	require.Equal(t, 1, loc.AttributeIndices().Len())
	frameType := d.AttributeTable().At(int(loc.AttributeIndices().At(0)))
	assert.Equal(t, "profile.frame.type", d.StringTable().At(int(frameType.KeyStrindex())))
	assert.Equal(t, "go", frameType.Value().Str())
	rawPC := d.LocationTable().At(int(stack.At(1)))
	assert.EqualValues(t, 400, rawPC.Address())
	assert.Zero(t, rawPC.AttributeIndices().Len())
	externalLoc := d.LocationTable().At(int(stack.At(2)))
	assert.EqualValues(t, 300, externalLoc.Address())
	assert.Zero(t, externalLoc.MappingIndex())
	assert.Zero(t, externalLoc.AttributeIndices().Len(), "a runtime marker does not identify the compiler of the sampled code")
	mapping := d.MappingTable().At(int(loc.MappingIndex()))
	assert.EqualValues(t, 100, mapping.MemoryStart())
	id := d.AttributeTable().At(int(mapping.AttributeIndices().At(0)))
	assert.Equal(t, "process.executable.build_id.gnu", d.StringTable().At(int(id.KeyStrindex())))
	assert.Equal(t, "abcdef", id.Value().Str())
	require.Equal(t, 2, mapping.AttributeIndices().Len())
	hasFunctions := d.AttributeTable().At(int(mapping.AttributeIndices().At(1)))
	assert.Equal(t, "pprof.mapping.has_functions", d.StringTable().At(int(hasFunctions.KeyStrindex())))
	assert.True(t, hasFunctions.Value().Bool())
	require.Equal(t, 2, loc.Lines().Len())
	line := loc.Lines().At(0)
	assert.EqualValues(t, 13, line.Line())
	fn := d.FunctionTable().At(int(line.FunctionIndex()))
	assert.Equal(t, "main.foo", d.StringTable().At(int(fn.NameStrindex())))
}

func TestEncodeInternsReachableDictionaryEntries(t *testing.T) {
	mapping := &profile.Mapping{ID: 1, File: "/app", BuildID: "abc", Start: 100, Limit: 200}
	duplicateMapping := *mapping
	duplicateMapping.ID = 2
	otherMapping := *mapping
	otherMapping.ID, otherMapping.BuildID = 3, "def"
	unusedMapping := &profile.Mapping{ID: 4, File: "/unused", BuildID: "unused-id"}

	fn := &profile.Function{ID: 1, Name: "app.run", Filename: "app.go", StartLine: 12}
	duplicateFn := *fn
	duplicateFn.ID = 2
	otherFn := *fn
	otherFn.ID, otherFn.StartLine = 3, 14
	unusedFn := &profile.Function{ID: 4, Name: "unused.fn"}

	loc := &profile.Location{ID: 1, Address: 120, Mapping: mapping, Line: []profile.Line{
		{Function: fn, Line: 20}, {Function: &otherFn, Line: 21},
	}}
	duplicateLoc := *loc
	duplicateLoc.ID, duplicateLoc.Mapping = 2, &duplicateMapping
	duplicateLoc.Line = []profile.Line{{Function: &duplicateFn, Line: 20}, loc.Line[1]}
	reversedLoc := *loc
	reversedLoc.ID, reversedLoc.Line = 3, []profile.Line{loc.Line[1], loc.Line[0]}
	otherLoc := *loc
	otherLoc.ID, otherLoc.Mapping = 4, &otherMapping
	unusedLoc := &profile.Location{ID: 5, Address: 999, Mapping: unusedMapping, Line: []profile.Line{{Function: unusedFn}}}

	stack := []*profile.Location{loc, &duplicateLoc, &reversedLoc, &otherLoc}
	p := &profile.Profile{
		SampleType:        []*profile.ValueType{{Type: "inuse_space", Unit: "bytes"}},
		DefaultSampleType: "inuse_space",
		Sample:            []*profile.Sample{{Location: stack, Value: []int64{42}}},
		Mapping:           []*profile.Mapping{mapping, &duplicateMapping, &otherMapping, unusedMapping},
		Function:          []*profile.Function{fn, &duplicateFn, &otherFn, unusedFn},
		Location:          append(append([]*profile.Location{}, stack...), unusedLoc),
	}
	var buf bytes.Buffer
	require.NoError(t, p.Write(&buf))
	var encoder Encoder
	wire, err := encoder.Encode([][]byte{buf.Bytes(), buf.Bytes()}, nil, "test", "")
	require.NoError(t, err)
	req := pprofileotlp.NewExportRequest()
	require.NoError(t, req.UnmarshalProto(wire))
	data := req.Profiles()
	d := data.Dictionary()
	require.Equal(t, 3, d.MappingTable().Len())  // sentinel and two build IDs
	require.Equal(t, 3, d.FunctionTable().Len()) // sentinel and two start lines
	require.Equal(t, 4, d.LocationTable().Len()) // sentinel and three distinct locations
	require.Equal(t, 2, d.StackTable().Len())
	assert.Equal(t, 4, d.AttributeTable().Len()) // sentinel, two build IDs, and frame type
	assert.NotContains(t, d.StringTable().AsRaw(), "/unused")
	assert.NotContains(t, d.StringTable().AsRaw(), "unused.fn")

	indices := d.StackTable().At(1).LocationIndices().AsRaw()
	require.Len(t, indices, len(stack))
	assert.Equal(t, indices[0], indices[1])
	assert.ElementsMatch(t, []int32{1, 2, 3}, []int32{indices[0], indices[2], indices[3]})
	base := d.LocationTable().At(int(indices[0]))
	reversed := d.LocationTable().At(int(indices[2]))
	assert.Equal(t, base.Lines().At(0).FunctionIndex(), reversed.Lines().At(1).FunctionIndex())
	assert.Equal(t, base.Lines().At(1).FunctionIndex(), reversed.Lines().At(0).FunctionIndex())
	assert.NotEqual(t, base.MappingIndex(), d.LocationTable().At(int(indices[3])).MappingIndex())

	scopes := data.ResourceProfiles().At(0).ScopeProfiles()
	require.Equal(t, 2, scopes.Len())
	first, second := scopes.At(0).Profiles().At(0), scopes.At(1).Profiles().At(0)
	assert.EqualValues(t, 1, first.Samples().At(0).StackIndex())
	assert.Equal(t, first.Samples().At(0).StackIndex(), second.Samples().At(0).StackIndex())
	defaultType, ok := scopes.At(0).Scope().Attributes().Get("pprof.scope.default_sample_type")
	require.True(t, ok)
	assert.Equal(t, "heap-live-size", defaultType.Str())
}

func TestIsGoFrame(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		wantGo     bool
	}{
		{"net/http.ListenAndServe", "net/http/server.go", true},
		{"runtime.goexit", "runtime/asm_arm64.s", true},
		{"internal/runtime/atomic.Load", "internal/runtime/atomic/atomic_amd64.s", true},
		{"_External", "runtime/proc.go", false},
		{"runtime._LostExternalCode", "runtime/proc.go", false},
		{"foreign_dispatch", "dispatch.c", false},
		{"foreign_asm", "dispatch.s", false},
		{"unknown", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.wantGo, isGoFrame(tc.name, tc.file))
		})
	}
}

func TestEncodeInvalid(t *testing.T) {
	var encoder Encoder
	_, err := encoder.Encode([][]byte{[]byte("not a pprof")}, nil, "", "")
	require.ErrorContains(t, err, "decode pprof payload")
	_, err = encoder.Encode(nil, map[string]any{"unknown": struct{}{}}, "", "")
	require.ErrorContains(t, err, "encode OTLP profile resource attributes")
}

func TestEncodeMalformedPprof(t *testing.T) {
	varint := func(n protowire.Number, v uint64) []byte {
		return protowire.AppendVarint(protowire.AppendTag(nil, n, protowire.VarintType), v)
	}
	message := func(n protowire.Number, b []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(nil, n, protowire.BytesType), b)
	}
	location := message(4, varint(1, 42))
	sampleType := message(1, nil)
	value := varint(2, 1)
	for _, tc := range []struct {
		test, want string
		fields     [][]byte
	}{
		{"missing sample type", "missing sample type", [][]byte{message(2, value)}},
		{"value count", "sample has 0 values", [][]byte{sampleType, message(2, nil)}},
		{"unknown location", "unknown sample location ID", [][]byte{sampleType, message(2, append(varint(1, 1), value...))}},
		{"duplicate location", "duplicate location ID", [][]byte{location, location}},
		{"zero location ID", "location ID 0", [][]byte{message(4, nil)}},
		{"unknown mapping", "unknown mapping ID", [][]byte{message(4, append(varint(1, 1), varint(2, 88)...))}},
		{"unknown function", "unknown function ID", [][]byte{message(4, append(varint(1, 1), message(4, varint(1, 88))...))}},
		{"bad symbol string index", "invalid string index in function", [][]byte{message(5, append(varint(1, 1), varint(2, 88)...))}},
		{"truncated sample", "decode pprof payload", [][]byte{sampleType, message(2, []byte{0x80})}},
		{"truncated packed sample values", "bad varint", [][]byte{sampleType, message(2, message(2, []byte{0x80}))}},
		{"duplicate time", "concatenated profiles", [][]byte{varint(9, 42), varint(9, 42)}},
		{"negative duration", "invalid timestamp or duration", [][]byte{varint(10, ^uint64(0))}},
	} {
		t.Run(tc.test, func(t *testing.T) {
			payload := message(6, nil) // required empty string at index 0
			for _, field := range tc.fields {
				payload = append(payload, field...)
			}
			var encoder Encoder
			wire, err := encoder.Encode([][]byte{payload}, nil, "", "")
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, wire)
		})
	}
}

func TestEncoderReusesGzipAcrossBatches(t *testing.T) {
	var encoder Encoder
	p := &profile.Profile{
		SampleType: []*profile.ValueType{{Type: "samples", Unit: "count"}},
		Sample:     []*profile.Sample{{Value: []int64{1}}},
	}
	var gz, raw bytes.Buffer
	require.NoError(t, p.Write(&gz))
	require.NoError(t, p.WriteUncompressed(&raw))
	payload := gz.Bytes()
	first, err := encoder.Encode([][]byte{payload, raw.Bytes()}, nil, "test", "")
	require.NoError(t, err)
	want := bytes.Clone(first)

	bad := bytes.Clone(payload)
	bad[len(bad)-8] ^= 1 // corrupt the checksum, not the message
	wire, err := encoder.Encode([][]byte{payload, bad}, nil, "test", "")
	require.ErrorContains(t, err, "decode pprof payload 1: decompressing")
	require.Nil(t, wire)

	p.Sample[0].Value[0] = 2
	var next bytes.Buffer
	require.NoError(t, p.Write(&next))
	payloads := [][]byte{raw.Bytes(), next.Bytes(), payload}
	got, err := encoder.Encode(payloads, nil, "test", "")
	require.NoError(t, err)
	require.Equal(t, want, first, "encoding another batch must not mutate a pending upload body")
	req := pprofileotlp.NewExportRequest()
	require.NoError(t, req.UnmarshalProto(got))
	scopes := req.Profiles().ResourceProfiles().At(0).ScopeProfiles()
	require.Equal(t, 3, scopes.Len())
	for i, value := range []int64{1, 2, 1} {
		p := scopes.At(i).Profiles().At(0)
		require.Equal(t, "samples", req.Profiles().Dictionary().StringTable().At(int(p.SampleType().TypeStrindex())))
		require.Equal(t, []int64{value}, p.Samples().At(0).Values().AsRaw())
	}
}

func TestHeadTailHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "short")
	require.NoError(t, os.WriteFile(path, []byte("abc"), 0600))
	assert.Equal(t, "a7e79e8a85da69bad5c3fea209342ac9", headTailHash(path))
	assert.Empty(t, headTailHash(path+".missing"))
}

func BenchmarkEncode(b *testing.B) {
	for _, fixture := range []string{"../pprofutils/test-fixtures/pprof.samples.cpu.001.pb.gz", "../fastdelta/testdata/big-heap.pprof"} {
		b.Run(filepath.Base(fixture), func(b *testing.B) {
			data, err := os.ReadFile(fixture)
			require.NoError(b, err)
			payloads := [][]byte{data}
			attrs := map[string]any{"service.name": "my-service"}
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			var encoder Encoder
			for b.Loop() {
				if _, err := encoder.Encode(payloads, attrs, "dd-trace-go", "test"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
