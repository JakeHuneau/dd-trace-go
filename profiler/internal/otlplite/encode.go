// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package otlplite

import (
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/richardartoul/molecule/src/protowire"
)

// Field numbers and wire types in this file follow profiles_service.proto and
// profiles.proto as shipped in proto/slim/otlp v1development v0.3.0, and the
// corresponding common.proto and resource.proto. Repeated empty strings and
// messages must be written: dropping an entry changes dictionary indices.

// AppendProto appends the encoded request to dst. On error it returns dst
// unchanged. Attribute values use ordinary Go types (see anyValue).
func (r *Request) AppendProto(dst []byte) ([]byte, error) {
	w := wire{buf: dst}
	for i := range r.Resources {
		m := w.start(1) // resource_profiles
		w.resource(&r.Resources[i])
		w.end(m)
	}
	m := w.start(2) // dictionary
	w.dictionary(&r.Dictionary)
	w.end(m)
	if w.err != nil {
		return dst, w.err
	}
	return w.buf, nil
}

type wire struct {
	buf []byte
	err error
}

func (w *wire) resource(r *ResourceProfiles) {
	m := w.start(1) // resource
	w.attributeMap(r.Attributes)
	w.end(m)
	for i := range r.Scopes {
		m := w.start(2) // scope_profiles
		w.scope(&r.Scopes[i])
		w.end(m)
	}
}

func (w *wire) scope(s *ScopeProfiles) {
	m := w.start(1) // scope
	w.string(1, s.Name)
	w.string(2, s.Version)
	for _, a := range s.Attributes {
		w.attribute(3, a.Key, a.Value)
	}
	w.end(m)
	for i := range s.Profiles {
		m := w.start(2) // profiles
		w.profile(&s.Profiles[i])
		w.end(m)
	}
}

func (w *wire) profile(p *Profile) {
	w.valueType(1, p.SampleType)
	for _, s := range p.Samples {
		m := w.start(2) // samples
		w.varint(1, uint64(s.Stack))
		w.varint(3, uint64(s.Link))
		if len(s.Values) != 0 {
			packed := w.start(4) // values: packed int64
			for _, v := range s.Values {
				w.buf = protowire.AppendVarint(w.buf, uint64(v))
			}
			w.end(packed)
		}
		w.end(m)
	}
	if p.Time != 0 {
		w.fixed64(3, p.Time)
	}
	w.varint(4, p.Duration)
	w.valueType(5, p.PeriodType)
	w.varint(6, uint64(p.Period))
}

func (w *wire) valueType(field byte, t ValueType) {
	m := w.start(field)
	w.varint(1, uint64(t.Type))
	w.varint(2, uint64(t.Unit))
	w.end(m)
}

func (w *wire) dictionary(d *Dictionary) {
	for _, v := range d.Mappings {
		m := w.start(1) // mapping_table
		w.varint(1, v.Start)
		w.varint(2, v.Limit)
		w.varint(3, v.Offset)
		w.varint(4, uint64(v.Filename))
		w.indices(5, v.Attributes)
		w.end(m)
	}
	for _, v := range d.Locations {
		m := w.start(2) // location_table
		w.varint(1, uint64(v.Mapping))
		w.varint(2, v.Address)
		for _, v := range v.Lines {
			line := w.start(3)
			w.varint(1, uint64(v.Function))
			w.varint(2, uint64(v.Line))
			w.end(line)
		}
		w.indices(4, v.Attributes)
		w.end(m)
	}
	for _, v := range d.Functions {
		m := w.start(3) // function_table
		w.varint(1, uint64(v.Name))
		w.varint(2, uint64(v.SystemName))
		w.varint(3, uint64(v.Filename))
		w.varint(4, uint64(v.StartLine))
		w.end(m)
	}
	for _, v := range d.Links {
		m := w.start(4) // link_table
		if v.TraceID != [16]byte{} {
			w.bytes(1, v.TraceID[:])
		}
		if v.SpanID != [8]byte{} {
			w.bytes(2, v.SpanID[:])
		}
		w.end(m)
	}
	for _, v := range d.Strings {
		w.rawString(5, v) // string_table: must include the empty string at zero
	}
	for _, v := range d.Attributes {
		m := w.start(6) // attribute_table
		w.varint(1, uint64(v.Key))
		w.anyValue(2, v.Value)
		w.end(m)
	}
	for _, v := range d.Stacks {
		m := w.start(7) // stack_table
		w.indices(1, v.Locations)
		w.end(m)
	}
}

func (w *wire) attributeMap(attrs map[string]any) {
	for _, key := range slices.Sorted(maps.Keys(attrs)) {
		w.attribute(1, key, attrs[key])
	}
}

func (w *wire) attribute(field byte, key string, value any) {
	m := w.start(field)
	w.string(1, key)
	w.anyValue(2, value)
	w.end(m)
}

func (w *wire) anyValue(field byte, v any) {
	if w.err != nil {
		return
	}
	m := w.start(field)
	// AnyValue is a oneof: don't omit default-valued members of a set type.
	switch v := v.(type) {
	case nil:
	case string:
		w.rawString(1, v)
	case bool:
		w.rawVarint(2, uint64(btoi(v)))
	case int64:
		w.rawVarint(3, uint64(v))
	case int:
		w.rawVarint(3, uint64(v))
	case int8:
		w.rawVarint(3, uint64(v))
	case int16:
		w.rawVarint(3, uint64(v))
	case int32:
		w.rawVarint(3, uint64(v))
	case uint:
		w.rawVarint(3, uint64(v))
	case uint8:
		w.rawVarint(3, uint64(v))
	case uint16:
		w.rawVarint(3, uint64(v))
	case uint32:
		w.rawVarint(3, uint64(v))
	case uint64:
		w.rawVarint(3, v)
	case float32:
		w.fixed64(4, math.Float64bits(float64(v)))
	case float64:
		w.fixed64(4, math.Float64bits(v))
	case []int64: // sample type order, without boxing each ordinal
		a := w.start(5)
		for _, n := range v {
			i := w.start(1)
			w.rawVarint(3, uint64(n))
			w.end(i)
		}
		w.end(a)
	case []any:
		a := w.start(5)
		for _, elem := range v {
			w.anyValue(1, elem)
		}
		w.end(a)
	case map[string]any:
		a := w.start(6)
		w.attributeMap(v)
		w.end(a)
	case []byte:
		w.bytes(7, v)
	default:
		w.err = fmt.Errorf("unsupported OTLP attribute type %T", v)
	}
	w.end(m)
}

func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (w *wire) indices(field byte, values []int32) {
	if len(values) == 0 {
		return
	}
	m := w.start(field)
	for _, v := range values {
		w.buf = protowire.AppendVarint(w.buf, uint64(v))
	}
	w.end(m)
}

// All fields we write have numbers below 16, so tags take one byte.
func (w *wire) varint(field byte, n uint64) {
	if n != 0 {
		w.rawVarint(field, n)
	}
}

func (w *wire) rawVarint(field byte, n uint64) {
	w.buf = protowire.AppendVarint(append(w.buf, field<<3|byte(protowire.VarintType)), n)
}

func (w *wire) fixed64(field byte, n uint64) {
	w.buf = protowire.AppendFixed64(append(w.buf, field<<3|byte(protowire.Fixed64Type)), n)
}

func (w *wire) string(field byte, s string) {
	if s != "" {
		w.rawString(field, s)
	}
}

func (w *wire) rawString(field byte, s string) {
	w.buf = append(w.lengthPrefix(field, len(s)), s...)
}

func (w *wire) bytes(field byte, b []byte) {
	w.buf = append(w.lengthPrefix(field, len(b)), b...)
}

func (w *wire) lengthPrefix(field byte, n int) []byte {
	return protowire.AppendVarint(append(w.buf, field<<3|byte(protowire.BytesType)), uint64(n))
}

// start reserves one length byte in the output. Most embedded records fit in
// that byte. For larger records end makes room for the remaining length bytes.
// This avoids keeping a parallel buffer for each nesting level.
func (w *wire) start(field byte) int {
	w.buf = append(w.buf, field<<3|byte(protowire.BytesType), 0)
	return len(w.buf)
}

func (w *wire) end(start int) {
	n := len(w.buf) - start
	if n < 128 {
		w.buf[start-1] = byte(n)
		return
	}
	var scratch [10]byte
	length := protowire.AppendVarint(scratch[:0], uint64(n))
	extra := len(length) - 1
	w.buf = append(w.buf, scratch[:extra]...)
	copy(w.buf[start+extra:], w.buf[start:start+n])
	copy(w.buf[start-1:], length)
}
