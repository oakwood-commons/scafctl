// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package telemetry owns all OpenTelemetry provider construction and is
// the single place in the binary that imports otel/sdk/* packages.
// Application packages import only the API packages (otel/trace, otel/metric,
// otel/log) or use the global accessors via otel.Tracer(), otel.Meter().
package telemetry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.27.0"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// EngineVersionKey is the OpenTelemetry resource attribute recording the
// underlying scafctl engine module version alongside service.version.
const EngineVersionKey = attribute.Key("scafctl.engine.version")

// Options configures the OTel SDK setup.
type Options struct {
	// ServiceName is the OTel resource service.name attribute.
	// Defaults to settings.CliBinaryName when empty.
	ServiceName string
	// ServiceVersion is the OTel resource service.version attribute.
	// Defaults to settings.EngineVersion() when empty.
	ServiceVersion string
	// EngineVersion is the OTel resource scafctl.engine.version attribute.
	// Defaults to settings.EngineVersion() when empty.
	EngineVersion string
	// Commit overrides the build commit resource attribute when non-empty.
	Commit string
	// BuildTime overrides the build timestamp resource attribute when non-empty.
	BuildTime string
	// ExporterEndpoint is the OTLP collector endpoint ("host:port" or "http(s)://...").
	// Overrides the OTEL_EXPORTER_OTLP_ENDPOINT environment variable.
	// When empty and the env var is also unset, remote export is disabled.
	ExporterEndpoint string
	// DisableExporter forces noop exporter initialization even when
	// ExporterEndpoint or OTEL_EXPORTER_OTLP_ENDPOINT is set.
	DisableExporter bool
	// Protocol selects the OTLP transport protocol: "grpc" (default) or "http/protobuf".
	// Overrides OTEL_EXPORTER_OTLP_PROTOCOL when non-empty.
	Protocol string
	// ExporterInsecure disables TLS for the OTLP connection.
	// Useful for local development against an OTel collector without TLS.
	ExporterInsecure bool
	// ExporterInsecureSet reports whether ExporterInsecure was explicitly configured
	// via CLI flag or configuration (preventing ambient OTEL_EXPORTER_OTLP_INSECURE
	// from overriding an explicit false setting on bare host:port endpoints).
	ExporterInsecureSet bool
	// Enabled explicitly enables or disables remote telemetry export.
	// When non-nil and false, remote export is disabled even when an endpoint is set.
	Enabled *bool
	// EnvPrefix is the application environment variable prefix (e.g. "SCAFCTL" or "ACME")
	// used to check <PREFIX>_TELEMETRY_DISABLED.
	EnvPrefix string
	// Headers holds static request headers merged with OTEL_EXPORTER_OTLP_HEADERS.
	Headers map[string]string
	// CAFile is an optional path to a PEM-encoded CA bundle appended to system roots.
	// Overrides OTEL_EXPORTER_OTLP_CERTIFICATE when non-empty.
	CAFile string
	// CACert is an optional inline PEM-encoded CA bundle appended to system roots.
	CACert string
	// TokenHolder provides lazy non-interactive bearer token injection for OTLP requests.
	TokenHolder *TokenHolder
	// SamplerType controls the trace sampler. Supported values:
	//   always_on  -- sample every span (default)
	//   always_off -- drop all spans
	//   traceidratio -- sample a fraction of spans (controlled by SamplerArg)
	SamplerType string
	// SamplerArg is the argument passed to the sampler.
	// For traceidratio this is the sampling ratio (0.0-1.0). Defaults to 1.0.
	SamplerArg float64
	// Debug surfaces internal OTel SDK export/flush errors to ErrorWriter (or os.Stderr)
	// when true. When false (default), SDK background/shutdown export errors are suppressed
	// so unreachable collectors never pollute CLI stderr.
	Debug bool
	// ErrorWriter overrides os.Stderr when Debug is true (primarily for tests).
	ErrorWriter io.Writer
}

// Setup initializes the OTel TracerProvider, LoggerProvider, and MeterProvider
// and registers them globally. It must be called before logger.GetWithOptions
// so that the otellogr bridge picks up the real SDK provider rather than the
// noop default.
//
// The returned shutdown function flushes buffered telemetry and must be called
// before process exit.
func Setup(ctx context.Context, opts Options) (shutdown func(context.Context) error, err error) {
	if opts.ServiceName == "" {
		opts.ServiceName = settings.CliBinaryName
	}
	if opts.ServiceVersion == "" {
		opts.ServiceVersion = settings.EngineVersion()
	}
	engineVer := opts.EngineVersion
	if engineVer == "" {
		engineVer = settings.EngineVersion()
	}
	commit := opts.Commit
	if commit == "" {
		commit = settings.VersionInformation.Commit
	}
	buildTime := opts.BuildTime
	if buildTime == "" {
		buildTime = settings.VersionInformation.BuildTime
	}

	configureOTelErrorHandler(opts.Debug, opts.ErrorWriter)

	sampler, samplerErr := parseSampler(opts.SamplerType, opts.SamplerArg)
	if samplerErr != nil {
		return nil, samplerErr
	}

	// Resolve OTLP endpoint unless telemetry is opted out via config, environment, or offline mode.
	endpoint := ""
	if !opts.DisableExporter && !IsDisabled(opts.Enabled, opts.EnvPrefix) {
		endpoint = strings.TrimSpace(opts.ExporterEndpoint)
		if endpoint == "" {
			endpoint = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
		}
	}

	var (
		protocol string
		ep       NormalizedEndpoint
		headers  map[string]string
		tlsCfg   *tls.Config
	)
	if endpoint != "" {
		protocol, err = ResolveProtocol(opts.Protocol)
		if err != nil {
			return nil, err
		}
		ep, err = normalizeEndpoint(endpoint, opts.ExporterInsecure, opts.ExporterInsecureSet)
		if err != nil {
			return nil, err
		}
		headers, err = mergeTelemetryHeaders(opts.Headers)
		if err != nil {
			return nil, err
		}
		if !ep.Insecure {
			tlsCfg, err = loadCustomTLSConfig(opts.CAFile, opts.CACert)
			if err != nil {
				return nil, err
			}
		}
	}

	res, resErr := sdkresource.New(ctx,
		sdkresource.WithAttributes(
			semconv.ServiceName(opts.ServiceName),
			semconv.ServiceVersion(opts.ServiceVersion),
			EngineVersionKey.String(engineVer),
			attribute.String(logger.CommitKey, commit),
			attribute.String(logger.BuildTimeKey, buildTime),
		),
		sdkresource.WithOS(),
		sdkresource.WithHost(),
	)
	if resErr != nil {
		// Merge error is non-fatal; fall back to partial resource.
		res = sdkresource.Default()
	}

	tpOpts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	}
	var (
		logProcessors []sdklog.Processor
		metricReaders []sdkmetric.Reader
		closeHTTP     func()
	)

	if endpoint != "" {
		traceExp, logExp, metricExp, httpCleanup, expErr := buildExporters(ctx, protocol, ep, tlsCfg, headers, opts.TokenHolder)
		if expErr != nil {
			return nil, expErr
		}
		closeHTTP = httpCleanup
		if traceExp != nil {
			tpOpts = append(tpOpts, sdktrace.WithBatcher(traceExp))
		}
		if logExp != nil {
			logProcessors = append(logProcessors, sdklog.NewBatchProcessor(logExp))
		}
		if metricExp != nil {
			metricReaders = append(metricReaders, sdkmetric.NewPeriodicReader(metricExp))
		}
	}

	// Always add a Prometheus bridge exporter so /metrics is scrape-able.
	promExp, promErr := prometheus.New()
	if promErr == nil {
		metricReaders = append(metricReaders, promExp)
	}

	tp := sdktrace.NewTracerProvider(tpOpts...)
	otel.SetTracerProvider(tp)

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	lpOpts := []sdklog.LoggerProviderOption{sdklog.WithResource(res)}
	for _, p := range logProcessors {
		lpOpts = append(lpOpts, sdklog.WithProcessor(p))
	}
	lp := sdklog.NewLoggerProvider(lpOpts...)
	otel.SetLoggerProvider(lp)

	mpOpts := []sdkmetric.Option{sdkmetric.WithResource(res)}
	for _, r := range metricReaders {
		mpOpts = append(mpOpts, sdkmetric.WithReader(r))
	}
	mp := sdkmetric.NewMeterProvider(mpOpts...)
	otel.SetMeterProvider(mp)

	return func(ctx context.Context) error {
		var errs []error
		if e := mp.Shutdown(ctx); e != nil {
			errs = append(errs, e)
		}
		if e := lp.Shutdown(ctx); e != nil {
			errs = append(errs, e)
		}
		if e := tp.Shutdown(ctx); e != nil {
			errs = append(errs, e)
		}
		if closeHTTP != nil {
			closeHTTP()
		}
		return errors.Join(errs...)
	}, nil
}

func configureOTelErrorHandler(debug bool, errWriter io.Writer) {
	if !debug {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
		otel.SetLogger(logr.Discard())
		return
	}
	w := errWriter
	if w == nil {
		w = os.Stderr
	}
	var mu sync.Mutex
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		if err != nil {
			mu.Lock()
			_, _ = fmt.Fprintf(w, "telemetry: %v\n", err)
			mu.Unlock()
		}
	}))
}

func buildExporters(
	ctx context.Context,
	protocol string,
	ep NormalizedEndpoint,
	tlsCfg *tls.Config,
	headers map[string]string,
	tokenHolder *TokenHolder,
) (sdktrace.SpanExporter, sdklog.Exporter, sdkmetric.Exporter, func(), error) {
	// Explicit Authorization header (from OTEL_EXPORTER_OTLP_HEADERS or telemetry.headers)
	// takes precedence over dynamic authProvider bearer tokens.
	effectiveHolder := tokenHolder
	if explicitAuth, hasExplicitAuth := headers["Authorization"]; hasExplicitAuth && strings.TrimSpace(explicitAuth) != "" {
		effectiveHolder = nil
	}

	if protocol == ProtocolHTTPProtobuf {
		scheme := "https"
		tlsClientCfg := tlsCfg
		if ep.Insecure {
			scheme = "http"
			tlsClientCfg = nil
		}
		httpClient, closeHTTP := buildOTLPHTTPClient(ep.Insecure, tlsClientCfg, headers, effectiveHolder)
		emptyHeaders := map[string]string{}

		traceOpts := []otlptracehttp.Option{
			otlptracehttp.WithEndpointURL(scheme + "://" + ep.HostPort + signalURLPath(ep.BasePath, "/v1/traces")),
			otlptracehttp.WithTLSClientConfig(tlsClientCfg),
			otlptracehttp.WithHeaders(emptyHeaders),
			otlptracehttp.WithHTTPClient(httpClient),
		}
		logOpts := []otlploghttp.Option{
			otlploghttp.WithEndpointURL(scheme + "://" + ep.HostPort + signalURLPath(ep.BasePath, "/v1/logs")),
			otlploghttp.WithTLSClientConfig(tlsClientCfg),
			otlploghttp.WithHeaders(emptyHeaders),
			otlploghttp.WithHTTPClient(httpClient),
		}
		metricOpts := []otlpmetrichttp.Option{
			otlpmetrichttp.WithEndpointURL(scheme + "://" + ep.HostPort + signalURLPath(ep.BasePath, "/v1/metrics")),
			otlpmetrichttp.WithTLSClientConfig(tlsClientCfg),
			otlpmetrichttp.WithHeaders(emptyHeaders),
			otlpmetrichttp.WithHTTPClient(httpClient),
		}
		if ep.Insecure {
			traceOpts = append(traceOpts, otlptracehttp.WithInsecure())
			logOpts = append(logOpts, otlploghttp.WithInsecure())
			metricOpts = append(metricOpts, otlpmetrichttp.WithInsecure())
		}

		traceExp, traceErr := otlptracehttp.New(ctx, traceOpts...)
		if traceErr != nil {
			closeHTTP()
			return nil, nil, nil, nil, traceErr
		}
		logExp, logErr := otlploghttp.New(ctx, logOpts...)
		if logErr != nil {
			_ = traceExp.Shutdown(ctx)
			closeHTTP()
			return nil, nil, nil, nil, logErr
		}
		metricExp, metricErr := otlpmetrichttp.New(ctx, metricOpts...)
		if metricErr != nil {
			_ = logExp.Shutdown(ctx)
			_ = traceExp.Shutdown(ctx)
			closeHTTP()
			return nil, nil, nil, nil, metricErr
		}
		if effectiveHolder != nil {
			return &authRequiredSpanExporter{inner: traceExp, holder: effectiveHolder},
				&authRequiredLogExporter{inner: logExp, holder: effectiveHolder},
				&authRequiredMetricExporter{inner: metricExp, holder: effectiveHolder},
				closeHTTP,
				nil
		}
		return traceExp, logExp, metricExp, closeHTTP, nil
	}

	traceOpts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(ep.HostPort)}
	logOpts := []otlploggrpc.Option{otlploggrpc.WithEndpoint(ep.HostPort)}
	metricOpts := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(ep.HostPort)}

	if ep.Insecure {
		insec := insecure.NewCredentials()
		traceOpts = append(traceOpts, otlptracegrpc.WithInsecure(), otlptracegrpc.WithTLSCredentials(insec))
		logOpts = append(logOpts, otlploggrpc.WithInsecure(), otlploggrpc.WithTLSCredentials(insec))
		metricOpts = append(metricOpts, otlpmetricgrpc.WithInsecure(), otlpmetricgrpc.WithTLSCredentials(insec))
	} else {
		creds := credentials.NewTLS(tlsCfg)
		traceOpts = append(traceOpts, otlptracegrpc.WithTLSCredentials(creds))
		logOpts = append(logOpts, otlploggrpc.WithTLSCredentials(creds))
		metricOpts = append(metricOpts, otlpmetricgrpc.WithTLSCredentials(creds))
	}
	if len(headers) > 0 {
		traceOpts = append(traceOpts, otlptracegrpc.WithHeaders(headers))
		logOpts = append(logOpts, otlploggrpc.WithHeaders(headers))
		metricOpts = append(metricOpts, otlpmetricgrpc.WithHeaders(headers))
	}
	if effectiveHolder != nil {
		dialOpt := grpc.WithPerRPCCredentials(&grpcBearerCreds{holder: effectiveHolder, insecure: ep.Insecure})
		traceOpts = append(traceOpts, otlptracegrpc.WithDialOption(dialOpt))
		logOpts = append(logOpts, otlploggrpc.WithDialOption(dialOpt))
		metricOpts = append(metricOpts, otlpmetricgrpc.WithDialOption(dialOpt))
	}

	traceExp, traceErr := otlptracegrpc.New(ctx, traceOpts...)
	if traceErr != nil {
		return nil, nil, nil, nil, traceErr
	}
	logExp, logErr := otlploggrpc.New(ctx, logOpts...)
	if logErr != nil {
		_ = traceExp.Shutdown(ctx)
		return nil, nil, nil, nil, logErr
	}
	metricExp, metricErr := otlpmetricgrpc.New(ctx, metricOpts...)
	if metricErr != nil {
		_ = logExp.Shutdown(ctx)
		_ = traceExp.Shutdown(ctx)
		return nil, nil, nil, nil, metricErr
	}
	if effectiveHolder != nil {
		return &authRequiredSpanExporter{inner: traceExp, holder: effectiveHolder},
			&authRequiredLogExporter{inner: logExp, holder: effectiveHolder},
			&authRequiredMetricExporter{inner: metricExp, holder: effectiveHolder},
			nil,
			nil
	}
	return traceExp, logExp, metricExp, nil, nil
}

type authRequiredSpanExporter struct {
	inner  sdktrace.SpanExporter
	holder *TokenHolder
}

func (e *authRequiredSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	tok := e.holder.Token(ctx)
	if tok == "" {
		return nil
	}
	return e.inner.ExportSpans(withResolvedBearerToken(ctx, tok), spans)
}

func (e *authRequiredSpanExporter) Shutdown(ctx context.Context) error {
	return e.inner.Shutdown(ctx)
}

type authRequiredLogExporter struct {
	inner  sdklog.Exporter
	holder *TokenHolder
}

func (e *authRequiredLogExporter) Export(ctx context.Context, records []sdklog.Record) error {
	tok := e.holder.Token(ctx)
	if tok == "" {
		return nil
	}
	return e.inner.Export(withResolvedBearerToken(ctx, tok), records)
}

func (e *authRequiredLogExporter) Shutdown(ctx context.Context) error {
	return e.inner.Shutdown(ctx)
}

func (e *authRequiredLogExporter) ForceFlush(ctx context.Context) error {
	return e.inner.ForceFlush(ctx)
}

type authRequiredMetricExporter struct {
	inner  sdkmetric.Exporter
	holder *TokenHolder
}

func (e *authRequiredMetricExporter) Temporality(kind sdkmetric.InstrumentKind) metricdata.Temporality {
	return e.inner.Temporality(kind)
}

func (e *authRequiredMetricExporter) Aggregation(kind sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return e.inner.Aggregation(kind)
}

func (e *authRequiredMetricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	tok := e.holder.Token(ctx)
	if tok == "" {
		return nil
	}
	return e.inner.Export(withResolvedBearerToken(ctx, tok), rm)
}

func (e *authRequiredMetricExporter) ForceFlush(ctx context.Context) error {
	return e.inner.ForceFlush(ctx)
}

func (e *authRequiredMetricExporter) Shutdown(ctx context.Context) error {
	return e.inner.Shutdown(ctx)
}

// parseSampler converts a sampler type string + argument into an sdktrace.Sampler.
// Recognised types: always_on (default), always_off, traceidratio.
func parseSampler(samplerType string, samplerArg float64) (sdktrace.Sampler, error) {
	switch strings.ToLower(strings.TrimSpace(samplerType)) {
	case "", "always_on":
		return sdktrace.AlwaysSample(), nil
	case "always_off":
		return sdktrace.NeverSample(), nil
	case "traceidratio":
		if samplerArg < 0 || samplerArg > 1 {
			return nil, fmt.Errorf("traceidratio sampler arg must be between 0.0 and 1.0, got %f", samplerArg)
		}
		return sdktrace.TraceIDRatioBased(samplerArg), nil
	default:
		return nil, fmt.Errorf("unknown sampler type %q (valid: always_on, always_off, traceidratio)", samplerType)
	}
}
