// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package pprof2otlp

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/DataDog/dd-trace-go/v2/profiler/internal/otlplite"
	"github.com/DataDog/dd-trace-go/v2/profiler/internal/pproflite"
)

type mappingKey struct {
	start, limit, offset uint64
	file                 string
	buildID              int32
	hasFunctions         bool
}

func (c *converter) mappingIndex(m pproflite.Mapping, strings []string) int32 {
	file := strings[m.Filename]
	// The Go runtime's pprof build ID, when present, comes from the GNU ELF
	// note. Otherwise use the OTel head/tail/length hash. Synthetic mappings
	// and inaccessible files cannot be identified; leave their locations
	// unmapped rather than emitting a Mapping without a required build ID.
	buildID := tableAttribute{key: "process.executable.build_id.gnu", value: strings[m.BuildID]}
	if buildID.value == "" {
		id, ok := c.hashes[file]
		if !ok {
			id = headTailHash(file)
			c.hashes[file] = id
		}
		if id == "" {
			return 0
		}
		buildID = tableAttribute{key: "process.executable.build_id.htlhash", value: id}
	}
	// runtime/pprof only emits HasFunctions among the mapping flags.
	key := mappingKey{
		start: m.MemoryStart, limit: m.MemoryLimit, offset: m.FileOffset, file: file,
		buildID: c.attr(buildID), hasFunctions: m.HasFunctions,
	}
	if idx, ok := c.mappings[key]; ok {
		return idx
	}
	idx := int32(len(c.dict.Mappings))
	out := otlplite.Mapping{
		Start: m.MemoryStart, Limit: m.MemoryLimit, Offset: m.FileOffset,
		Filename: c.str(file), Attributes: []int32{key.buildID},
	}
	if key.hasFunctions {
		out.Attributes = append(out.Attributes, c.attr(tableAttribute{key: "pprof.mapping.has_functions", boolean: true}))
	}
	c.dict.Mappings = append(c.dict.Mappings, out)
	c.mappings[key] = idx
	return idx
}

func headTailHash(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const page = 4096
	var input [2*page + 8]byte
	size := info.Size()
	n := int(min(size, page))
	if _, err := f.ReadAt(input[:n], 0); err != nil {
		return ""
	}
	if _, err := f.ReadAt(input[n:2*n], size-int64(n)); err != nil {
		return ""
	}
	binary.BigEndian.PutUint64(input[2*n:], uint64(size))
	sum := sha256.Sum256(input[:2*n+8])
	return hex.EncodeToString(sum[:16])
}
