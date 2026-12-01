// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package otlplite

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pprofile/pprofileotlp"
)

func TestAppendProto(t *testing.T) {
	long := strings.Repeat("s", 16384)
	request := Request{
		Resources: []ResourceProfiles{{
			Attributes: map[string]any{"empty": "", "zero": 0, "false": false, "long": long,
				"nested": []any{map[string]any{"bytes": []byte{1, 2}, "double": 0.5}}},
			Scopes: []ScopeProfiles{{Name: "test", Version: "v1", Attributes: []Attribute{{Key: "order", Value: []int64{0, 1}}},
				Profiles: []Profile{{SampleType: ValueType{Type: 1}, Time: math.MaxUint64, Duration: 17, Period: -1,
					Samples: []Sample{{Stack: 1, Link: 1, Values: []int64{0, 42, -42, math.MinInt64}}}}}}},
		}},
		Dictionary: Dictionary{
			Mappings:   []Mapping{{}, {Start: 1, Limit: 2, Offset: 3, Filename: 1, Attributes: []int32{1}}},
			Locations:  []Location{{}, {Mapping: 1, Address: 2, Lines: []Line{{Function: 1, Line: -3}}}},
			Functions:  []Function{{}, {Name: 1, SystemName: 2, Filename: 3, StartLine: 4}},
			Links:      []Link{{}, {TraceID: [16]byte{1}, SpanID: [8]byte{2}}},
			Strings:    []string{"", "one", "two", long},
			Attributes: []DictionaryAttribute{{}, {Key: 1, Value: true}},
			Stacks:     []Stack{{}, {Locations: []int32{0, 1}}},
		},
	}
	wire, err := request.AppendProto([]byte("prefix"))
	require.NoError(t, err)
	require.Equal(t, "prefix", string(wire[:6]))
	decoded := pprofileotlp.NewExportRequest()
	require.NoError(t, decoded.UnmarshalProto(wire[6:]))
	r := decoded.Profiles().ResourceProfiles().At(0)
	require.Equal(t, request.Resources[0].Attributes["long"], r.Resource().Attributes().AsRaw()["long"])
	require.Equal(t, map[string]any{"empty": "", "zero": int64(0), "false": false, "long": long,
		"nested": []any{map[string]any{"bytes": []byte{1, 2}, "double": 0.5}}}, r.Resource().Attributes().AsRaw())
	scope := r.ScopeProfiles().At(0)
	require.Equal(t, "test", scope.Scope().Name())
	require.Equal(t, "v1", scope.Scope().Version())
	require.Equal(t, []any{int64(0), int64(1)}, scope.Scope().Attributes().AsRaw()["order"])
	p := scope.Profiles().At(0)
	require.Equal(t, uint64(math.MaxUint64), uint64(p.Time()))
	require.Equal(t, uint64(17), p.DurationNano())
	require.Equal(t, int64(-1), p.Period())
	require.Equal(t, int32(1), p.SampleType().TypeStrindex())
	s := p.Samples().At(0)
	require.Equal(t, []int64{0, 42, -42, math.MinInt64}, s.Values().AsRaw())
	require.Equal(t, int32(1), s.StackIndex())
	require.Equal(t, int32(1), s.LinkIndex())
	d := decoded.Profiles().Dictionary()
	require.Equal(t, request.Dictionary.Strings, d.StringTable().AsRaw())
	require.Equal(t, 2, d.MappingTable().Len())
	require.Equal(t, []int32{1}, d.MappingTable().At(1).AttributeIndices().AsRaw())
	require.Equal(t, int64(-3), d.LocationTable().At(1).Lines().At(0).Line())
	require.Equal(t, int32(2), d.FunctionTable().At(1).SystemNameStrindex())
	require.True(t, d.LinkTable().At(0).TraceID().IsEmpty())
	require.Equal(t, request.Dictionary.Links[1].TraceID, [16]byte(d.LinkTable().At(1).TraceID()))
	require.Equal(t, request.Dictionary.Links[1].SpanID, [8]byte(d.LinkTable().At(1).SpanID()))
	require.True(t, d.AttributeTable().At(1).Value().Bool())
	require.Equal(t, []int32{0, 1}, d.StackTable().At(1).LocationIndices().AsRaw())
}

func TestAppendProtoAttributeError(t *testing.T) {
	r := Request{Resources: []ResourceProfiles{{Attributes: map[string]any{"bad": struct{}{}}}}}
	wire, err := r.AppendProto([]byte("prefix"))
	require.ErrorContains(t, err, "unsupported OTLP attribute type")
	require.Equal(t, "prefix", string(wire))
}
