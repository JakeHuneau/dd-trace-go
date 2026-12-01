// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2026 Datadog, Inc.

package profiler

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/DataDog/dd-trace-go/v2/internal"
	"github.com/DataDog/dd-trace-go/v2/internal/globalconfig"
	"github.com/DataDog/dd-trace-go/v2/internal/version"

	"go.opentelemetry.io/otel/sdk/resource"
)

const (
	otelServiceKey = "service.name"
	otelEnvKey     = "deployment.environment.name"
	otelVersionKey = "service.version"
	otelHostKey    = "host.name"
)

func otlpResource(cfg *config) map[string]any {
	attrs := map[string]any{
		"telemetry.sdk.name":      "dd-trace-go",
		"telemetry.sdk.language":  "go",
		"telemetry.sdk.version":   version.Tag,
		"process.pid":             int64(os.Getpid()),
		"process.runtime.name":    "go",
		"process.runtime.version": strings.TrimPrefix(runtime.Version(), "go"),
		"host.arch":               runtime.GOARCH,
		"os.type":                 runtime.GOOS,
		"service.instance.id":     globalconfig.RuntimeID(),
	}
	service := "unknown_service"
	if os.Args[0] != "" {
		service += ":" + filepath.Base(os.Args[0])
	}
	attrs[otelServiceKey] = service

	// The SDK parses OTEL_RESOURCE_ATTRIBUTES using the OTel escaping rules
	// and applies OTEL_SERVICE_NAME on top of service.name.
	for _, kv := range resource.Environment().Attributes() {
		if kv.Key == otelServiceKey && kv.Value.AsString() == "" {
			continue
		}
		attrs[string(kv.Key)] = kv.Value.AsString()
	}
	if value, ok := attrs["deployment.environment"]; ok {
		if name, _ := attrs[otelEnvKey].(string); name == "" {
			attrs[otelEnvKey] = value
		}
		delete(attrs, "deployment.environment")
	}

	// Resource precedence varies across signals. Profiles follow metrics for
	// service, environment, and version: normalize aliases before overlaying
	// tags so an identity has one canonical key. Merge per key to keep
	// nonconflicting OTel attributes, and apply dedicated profiler settings
	// last so generic tags don't override an explicitly configured identity.
	for _, tag := range cfg.otlpTags {
		key, val, _ := strings.Cut(tag, ":")
		switch key {
		case "service":
			key = otelServiceKey
		case "env", "deployment.environment":
			key = otelEnvKey
		case "version":
			key = otelVersionKey
		case "host":
			key = otelHostKey
		case "runtime-id":
			key = "service.instance.id"
		case "runtime_version":
			key = "process.runtime.version"
		case "runtime_arch":
			key = "host.arch"
		case "runtime_os":
			key = "os.type"
		case "profiler_version":
			key = "telemetry.sdk.version"
		case "process_id":
			if pid, err := strconv.ParseInt(val, 10, 64); err == nil {
				attrs["process.pid"] = pid
			}
			continue
		case internal.TagRepositoryURL:
			key = "vcs.repository.url.full"
		case internal.TagCommitSha:
			key = "vcs.ref.head.revision"
		case "", "runtime_compiler":
			continue
		}
		if key != otelServiceKey || val != "" {
			attrs[key] = val
		}
	}
	if cfg.serviceConfigured && cfg.service != "" {
		attrs[otelServiceKey] = cfg.service
	}
	for key, val := range map[string]string{otelEnvKey: cfg.env, otelVersionKey: cfg.version, otelHostKey: cfg.hostname} {
		if val != "" {
			attrs[key] = val
		}
	}
	return attrs
}
