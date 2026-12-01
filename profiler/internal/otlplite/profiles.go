// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

// Package otlplite encodes the subset of OTLP profiles emitted by the Go profiler.
// It does not interpret pprof or build the request's dictionary.
package otlplite

// Request represents an OTLP v1development ExportProfilesServiceRequest.
// Dictionary indices refer to entries in this request; callers supply the
// reserved zero entry in each table.
type Request struct {
	Resources  []ResourceProfiles
	Dictionary Dictionary
}

type ResourceProfiles struct {
	Attributes map[string]any
	Scopes     []ScopeProfiles
}

type ScopeProfiles struct {
	Name, Version string
	Attributes    []Attribute
	Profiles      []Profile
}

type Attribute struct {
	Key   string
	Value any
}

type Profile struct {
	SampleType, PeriodType ValueType
	Samples                []Sample
	Time, Duration         uint64
	Period                 int64
}

type ValueType struct {
	Type, Unit int32 // string table indices
}

type Sample struct {
	Stack, Link int32
	Values      []int64
}

type Dictionary struct {
	Mappings   []Mapping
	Locations  []Location
	Functions  []Function
	Links      []Link
	Strings    []string
	Attributes []DictionaryAttribute
	Stacks     []Stack
}

type Mapping struct {
	Start, Limit, Offset uint64
	Filename             int32
	Attributes           []int32
}

type Location struct {
	Mapping    int32
	Address    uint64
	Lines      []Line
	Attributes []int32
}

type Line struct {
	Function int32
	Line     int64
}

type Function struct {
	Name, SystemName, Filename int32
	StartLine                  int64
}

type Link struct {
	TraceID [16]byte
	SpanID  [8]byte
}

type DictionaryAttribute struct {
	Key   int32 // string table index
	Value any
}

type Stack struct {
	Locations []int32
}
