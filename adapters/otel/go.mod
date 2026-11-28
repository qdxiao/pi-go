module github.com/qdxiao/pi-go/adapters/otel

go 1.23.7

require (
	github.com/qdxiao/pi-go v1.0.0-rc.1
	go.opentelemetry.io/otel v1.34.0
	go.opentelemetry.io/otel/metric v1.34.0
	go.opentelemetry.io/otel/trace v1.34.0
)

replace github.com/qdxiao/pi-go => ../..
