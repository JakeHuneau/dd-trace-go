// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package otlp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeResponse(t *testing.T) {
	// Use wire fixtures to check the OTLP field numbers and wire types.
	for _, tc := range []struct {
		name    string
		wire    string
		want    ExportResult
		wantErr bool
	}{
		{name: "full success"},
		{name: "empty partial success", wire: "\x0a\x00"},
		{name: "warning", wire: "\x0a\x09\x12\x07warning", want: ExportResult{HasMessage: true}},
		{name: "rejected profiles", wire: "\x0a\x02\x08\x02", want: ExportResult{RejectedProfiles: 2}},
		{name: "rejected profiles with message", wire: "\x0a\x0b\x08\x02\x12\x07warning", want: ExportResult{RejectedProfiles: 2, HasMessage: true}},
		{name: "unknown fields at both levels", wire: "\x10\x01\x0a\x04\x08\x02\x18\x01", want: ExportResult{RejectedProfiles: 2}},
		{name: "merge partial success", wire: "\x0a\x02\x08\x02\x0a\x09\x12\x07warning", want: ExportResult{RejectedProfiles: 2, HasMessage: true}},
		{name: "last message wins", wire: "\x0a\x09\x12\x07warning\x0a\x02\x12\x00"},
		{name: "truncated response", wire: "\x0a\x02\x08", wantErr: true},
		{name: "truncated partial success", wire: "\x0a\x01\x08", wantErr: true},
		{name: "invalid partial success type", wire: "\x08\x01", wantErr: true},
		{name: "invalid rejection count type", wire: "\x0a\x02\x0a\x00", wantErr: true},
		{name: "invalid diagnostic type", wire: "\x0a\x02\x10\x01", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeResponse([]byte(tc.wire))
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
}
