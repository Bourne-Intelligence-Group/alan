module github.com/Bourne-Intelligence-Group/alan/observe/otel

go 1.27.5

require (
	github.com/Bourne-Intelligence-Group/alan v0.3.0
	go.opentelemetry.io/otel v1.48.0
	go.opentelemetry.io/otel/metric v1.48.0
	go.opentelemetry.io/otel/sdk v1.48.0
	go.opentelemetry.io/otel/sdk/metric v1.48.0
	go.opentelemetry.io/otel/trace v1.48.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-sqlite3 v1.14.53 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

// Development uses the observe package in this checkout. Consumers do not
// see this replace: they get the alan version required above, which must be
// the release that ships with this module's tag (observe/otel/vX.Y.Z). CI
// checks that it matches VERSION in tools/qualify_consumer.py. See
// docs/releases/consumer.md, "Release the OpenTelemetry module".
replace github.com/Bourne-Intelligence-Group/alan => ../..
