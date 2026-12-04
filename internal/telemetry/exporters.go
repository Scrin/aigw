package telemetry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"

	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc/credentials"

	"github.com/Scrin/aigw/internal/config"
)

// TLSConfig builds a client TLS config: the system roots or a CA file, a client certificate, a server name.
func TLSConfig(t config.TLS) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: t.ServerName, InsecureSkipVerify: t.InsecureSkipVerify}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading the CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s holds no PEM certificates", t.CAFile)
		}
		cfg.RootCAs = pool
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("reading the client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

func newSpanExporter(ctx context.Context, e Endpoint) (sdktrace.SpanExporter, error) {
	tlsCfg, err := TLSConfig(e.TLS)
	if err != nil {
		return nil, err
	}
	secure := strings.HasPrefix(e.URL, "https://")
	if e.Protocol == config.ProtocolGRPC {
		opts := []otlptracegrpc.Option{
			otlptracegrpc.WithEndpointURL(e.URL), otlptracegrpc.WithHeaders(e.Headers), otlptracegrpc.WithTimeout(e.Timeout),
		}
		if e.Compression == "gzip" {
			opts = append(opts, otlptracegrpc.WithCompressor("gzip"))
		}
		if secure {
			opts = append(opts, otlptracegrpc.WithTLSCredentials(credentials.NewTLS(tlsCfg)))
		}
		return otlptracegrpc.New(ctx, opts...)
	}
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(e.URL), otlptracehttp.WithHeaders(e.Headers), otlptracehttp.WithTimeout(e.Timeout),
	}
	if e.Compression == "gzip" {
		opts = append(opts, otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
	} else {
		opts = append(opts, otlptracehttp.WithCompression(otlptracehttp.NoCompression))
	}
	if secure {
		opts = append(opts, otlptracehttp.WithTLSClientConfig(tlsCfg))
	}
	return otlptracehttp.New(ctx, opts...)
}

func newLogExporter(ctx context.Context, e Endpoint) (sdklog.Exporter, error) {
	tlsCfg, err := TLSConfig(e.TLS)
	if err != nil {
		return nil, err
	}
	secure := strings.HasPrefix(e.URL, "https://")
	if e.Protocol == config.ProtocolGRPC {
		opts := []otlploggrpc.Option{
			otlploggrpc.WithEndpointURL(e.URL), otlploggrpc.WithHeaders(e.Headers), otlploggrpc.WithTimeout(e.Timeout),
		}
		if e.Compression == "gzip" {
			opts = append(opts, otlploggrpc.WithCompressor("gzip"))
		}
		if secure {
			opts = append(opts, otlploggrpc.WithTLSCredentials(credentials.NewTLS(tlsCfg)))
		}
		return otlploggrpc.New(ctx, opts...)
	}
	opts := []otlploghttp.Option{
		otlploghttp.WithEndpointURL(e.URL), otlploghttp.WithHeaders(e.Headers), otlploghttp.WithTimeout(e.Timeout),
	}
	if e.Compression == "gzip" {
		opts = append(opts, otlploghttp.WithCompression(otlploghttp.GzipCompression))
	} else {
		opts = append(opts, otlploghttp.WithCompression(otlploghttp.NoCompression))
	}
	if secure {
		opts = append(opts, otlploghttp.WithTLSClientConfig(tlsCfg))
	}
	return otlploghttp.New(ctx, opts...)
}
