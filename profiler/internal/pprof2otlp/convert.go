// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

// Package pprof2otlp converts batches of Go runtime profiles into OTLP.
package pprof2otlp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/DataDog/dd-trace-go/v2/profiler/internal/otlplite"
	"github.com/DataDog/dd-trace-go/v2/profiler/internal/pproflite"
)

// Encode converts gzipped or uncompressed runtime pprof protobufs into one
// ExportProfilesServiceRequest. The result is independent of later calls to Encode.
func (e *Encoder) Encode(payloads [][]byte, attrs map[string]any, scope, version string) ([]byte, error) {
	// Large profiles are allowed, but don't retain their buffers between batches.
	const maxRetainedProfile = 8 << 20
	defer func() {
		if e.raw.Cap() > maxRetainedProfile {
			e.raw = bytes.Buffer{}
		}
	}()
	data := otlplite.Request{
		Resources: []otlplite.ResourceProfiles{{Attributes: attrs, Scopes: make([]otlplite.ScopeProfiles, 0, len(payloads))}},
		Dictionary: otlplite.Dictionary{
			Strings: []string{""}, Mappings: []otlplite.Mapping{{}}, Locations: []otlplite.Location{{}},
			Functions: []otlplite.Function{{}}, Stacks: []otlplite.Stack{{}}, Links: []otlplite.Link{{}},
			Attributes: []otlplite.DictionaryAttribute{{}},
		},
	}
	c := converter{
		dict:      &data.Dictionary,
		strings:   map[string]int32{"": 0},
		stacks:    map[string]int32{"": 0},
		mappings:  make(map[mappingKey]int32),
		functions: map[functionKey]int32{{}: 0},
		locations: make(map[string]int32),
		attrs:     make(map[tableAttribute]int32),
		hashes:    make(map[string]string),
	}
	rp := &data.Resources[0]
	d := pproflite.NewDecoder(nil)
	for i, payload := range payloads {
		raw, err := e.uncompress(payload)
		if err != nil {
			return nil, fmt.Errorf("decode pprof payload %d: decompressing: %w", i, err)
		}
		d.Reset(raw)
		p, err := indexPprof(d)
		if err != nil {
			return nil, fmt.Errorf("decode pprof payload %d: %w", i, err)
		}
		// Each pprof has its own sample type order and default, so keep them
		// in separate scopes even when the instrumentation scope name is the same.
		sp := otlplite.ScopeProfiles{Name: scope, Version: version}
		if err := c.addProfile(&sp, d, &p); err != nil {
			return nil, fmt.Errorf("decode pprof payload %d: %w", i, err)
		}
		rp.Scopes = append(rp.Scopes, sp)
	}
	// Use the last encoded batch as a capacity hint, not a reusable buffer:
	// the caller owns the returned bytes and can retain them for retries.
	wire, err := data.AppendProto(make([]byte, 0, e.wireCapacity))
	if err != nil {
		return nil, fmt.Errorf("encode OTLP profile resource attributes: %w", err)
	}
	e.wireCapacity = min(len(wire)+16, maxRetainedProfile)
	return wire, nil
}

type converter struct {
	dict    *otlplite.Dictionary
	strings map[string]int32
	stacks  map[string]int32
	links   map[otlplite.Link]int32
	attrs   map[tableAttribute]int32
	hashes  map[string]string

	mappings  map[mappingKey]int32
	functions map[functionKey]int32
	locations map[string]int32
}

func (c *converter) str(s string) int32 {
	if idx, ok := c.strings[s]; ok {
		return idx
	}
	idx := int32(len(c.dict.Strings))
	c.dict.Strings = append(c.dict.Strings, s)
	c.strings[s] = idx
	return idx
}

type tableAttribute struct {
	key, value string
	boolean    bool
}

func (c *converter) attr(key tableAttribute) int32 {
	if idx, ok := c.attrs[key]; ok {
		return idx
	}
	idx := int32(len(c.dict.Attributes))
	entry := otlplite.DictionaryAttribute{Key: c.str(key.key)}
	if key.boolean {
		entry.Value = true
	} else {
		entry.Value = key.value
	}
	c.dict.Attributes = append(c.dict.Attributes, entry)
	c.attrs[key] = idx
	return idx
}

// otlpSampleType converts a Go sample type to the equivalent sample type name
// used by the eBPF profiler.
func otlpSampleType(name, unit string, isCPU bool) string {
	switch {
	case name == "cpu" && unit == "nanoseconds":
		return "cpu-time"
	case isCPU && name == "samples" && unit == "count":
		return "cpu-samples"
	case name == "inuse_objects" && unit == "count":
		return "heap-live-samples"
	case name == "inuse_space" && unit == "bytes":
		return "heap-live-size"
	case name == "alloc_objects" && unit == "count":
		return "alloc-samples"
	case name == "alloc_space" && unit == "bytes":
		return "alloc-size"
	default:
		return name
	}
}

func (c *converter) addProfile(scope *otlplite.ScopeProfiles, d *pproflite.Decoder, p *pprofIndex) error {
	if len(p.sampleTypes) == 0 {
		return d.FieldEach(func(pproflite.Field) error {
			return fmt.Errorf("missing sample type information")
		}, pproflite.SampleDecoder)
	}
	// OTLP carries one value type per profile. Split the columns without
	// copying the stack, symbol, and mapping tables for each column.
	profiles := make([]otlplite.Profile, len(p.sampleTypes))
	scope.Profiles = profiles
	order := make([]int64, len(profiles))
	// Only CPU profiles turn trace/span labels into OTLP links. CPU samples
	// without a link are summed by stack because their other labels are dropped.
	var isCPU bool
	for _, typ := range p.sampleTypes {
		if p.strings[typ.Type] == "cpu" && p.strings[typ.Unit] == "nanoseconds" {
			isCPU = true
			break
		}
	}
	periodType := otlplite.ValueType{Type: c.str(p.strings[p.periodType.Type]), Unit: c.str(p.strings[p.periodType.Unit])}
	defaultType := p.strings[p.defaultType]
	for i, typ := range p.sampleTypes {
		name, unit := p.strings[typ.Type], p.strings[typ.Unit]
		name = otlpSampleType(name, unit, isCPU)
		if typ.Type == p.defaultType {
			defaultType = name
		}
		order[i] = int64(i)
		profiles[i] = otlplite.Profile{
			Time: uint64(p.time), Duration: uint64(p.duration), Period: p.period,
			PeriodType: periodType, SampleType: otlplite.ValueType{Type: c.str(name), Unit: c.str(unit)},
		}
	}
	if defaultType != "" {
		scope.Attributes = append(scope.Attributes, otlplite.Attribute{Key: "pprof.scope.default_sample_type", Value: defaultType})
	}
	scope.Attributes = append(scope.Attributes, otlplite.Attribute{Key: "pprof.scope.sample_type_order", Value: order})

	// Intern only locations reached from samples (and their mappings and
	// functions). Cache conversion by ID in this payload, but share indexes
	// by wire content across all payloads in the request.
	mappings := make(map[uint64]int32, len(p.mappings))
	type sampleKey struct{ stack, link int32 }
	rows := make(map[sampleKey]int)
	var scratch [128]byte
	stackKey := scratch[:0]
	var firstValues []int64
	return d.FieldEach(func(f pproflite.Field) error {
		sample := f.(*pproflite.Sample)
		if len(sample.Value) != len(profiles) {
			return fmt.Errorf("sample has %d values for %d sample types", len(sample.Value), len(profiles))
		}
		stackKey = stackKey[:0]
		for _, id := range sample.LocationID {
			i, ok := p.locationIDs[id]
			if !ok {
				return fmt.Errorf("unknown sample location ID %d", id)
			}
			loc := &p.locations[i]
			if loc.otlp < 0 {
				var mapping int32
				if loc.mapping != 0 {
					mapping, ok = mappings[loc.mapping]
					if !ok {
						mapping = c.mappingIndex(p.mappings[loc.mapping], p.strings)
						mappings[loc.mapping] = mapping
					}
				}
				loc.otlp = c.locationIndex(p, loc, mapping)
			}
			stackKey = binary.LittleEndian.AppendUint32(stackKey, uint32(loc.otlp))
		}
		idx, ok := c.stacks[string(stackKey)]
		if !ok {
			idx = int32(len(c.dict.Stacks))
			indices := make([]int32, len(sample.LocationID))
			for i := range indices {
				indices[i] = int32(binary.LittleEndian.Uint32(stackKey[i*4:]))
			}
			c.dict.Stacks = append(c.dict.Stacks, otlplite.Stack{Locations: indices})
			c.stacks[string(stackKey)] = idx
		}
		key := sampleKey{stack: idx}
		if isCPU {
			trace, span, err := p.linkLabels(sample.Label)
			if err != nil {
				return err
			}
			key.link = c.linkIndex(trace, span)
		}
		if row, exists := rows[key]; exists {
			for i, v := range sample.Value {
				out := &profiles[i].Samples[row]
				if isCPU && key.link == 0 {
					// These are totals for pprof label groups that no longer
					// have distinct identities in OTLP. Keep one total per stack.
					out.Values[0] += v
				} else {
					out.Values = append(out.Values, v)
				}
			}
			return nil
		}
		rows[key] = len(rows)
		for i, v := range sample.Value {
			// Most rows have exactly one value. Share backing storage but cap
			// each row's slice so a later append cannot overwrite its neighbor.
			if len(firstValues) == 0 {
				firstValues = make([]int64, 256)
			}
			firstValues[0] = v
			profiles[i].Samples = append(profiles[i].Samples, otlplite.Sample{
				Stack: key.stack, Link: key.link, Values: firstValues[:1:1],
			})
			firstValues = firstValues[1:]
		}
		return nil
	}, pproflite.SampleDecoder)
}

type functionKey struct {
	name, systemName, filename string
	startLine                  int64
}

func (c *converter) functionIndex(key functionKey) int32 {
	if idx, ok := c.functions[key]; ok {
		return idx
	}
	idx := int32(len(c.dict.Functions))
	c.dict.Functions = append(c.dict.Functions, otlplite.Function{
		Name: c.str(key.name), SystemName: c.str(key.systemName), Filename: c.str(key.filename), StartLine: key.startLine,
	})
	c.functions[key] = idx
	return idx
}

func (c *converter) locationIndex(p *pprofIndex, loc *indexedLocation, mapping int32) int32 {
	lines := p.lines[loc.start:loc.end]
	if loc.address == 0 && mapping == 0 && len(lines) == 0 {
		return 0
	}
	var scratch [128]byte
	var functionScratch [8]int32
	key := binary.AppendUvarint(scratch[:0], loc.address)
	key = binary.AppendUvarint(key, uint64(mapping))
	functions := functionScratch[:0]
	// Frame type is determined by the canonical functions, so it doesn't
	// need to be part of the key separately.
	isGo := len(lines) != 0
	for _, line := range lines {
		f := p.functions[line.FunctionID]
		fnKey := functionKey{p.strings[f.Name], p.strings[f.SystemName], p.strings[f.FileName], f.StartLine}
		isGo = isGo && isGoFrame(fnKey.name, fnKey.filename)
		fn := c.functionIndex(fnKey)
		functions = append(functions, fn)
		key = binary.AppendUvarint(key, uint64(fn))
		key = binary.AppendVarint(key, line.Line)
	}
	if idx, ok := c.locations[string(key)]; ok {
		return idx
	}
	idx := int32(len(c.dict.Locations))
	out := otlplite.Location{Address: loc.address, Mapping: mapping, Lines: make([]otlplite.Line, len(lines))}
	for i, line := range lines {
		out.Lines[i] = otlplite.Line{Function: functions[i], Line: line.Line}
	}
	if isGo {
		out.Attributes = []int32{c.attr(tableAttribute{key: "profile.frame.type", value: "go"})}
	}
	c.dict.Locations = append(c.dict.Locations, out)
	c.locations[string(key)] = idx
	return idx
}

func isGoFrame(name, filename string) bool {
	// These runtime symbols attribute CPU time when the real stack is
	// unavailable. The source file of the marker does not describe that stack.
	switch strings.TrimPrefix(name, "runtime.") {
	case "_External", "_ExternalCode", "_LostExternalCode", "_VDSO", "_System", "_GC", "_LostSIGPROFDuringAtomic64":
		return false
	}
	return strings.HasSuffix(filename, ".go") ||
		(strings.HasSuffix(filename, ".s") && (strings.HasPrefix(name, "runtime.") || strings.HasPrefix(name, "internal/runtime/")))
}
