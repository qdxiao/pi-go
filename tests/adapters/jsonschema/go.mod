module github.com/qdxiao/pi-go/tests/adapters/jsonschema

go 1.23.7

require (
	github.com/qdxiao/pi-go v0.0.0
	github.com/qdxiao/pi-go/adapters/jsonschema v0.0.0
)

require github.com/santhosh-tekuri/jsonschema/v5 v5.3.1 // indirect

replace github.com/qdxiao/pi-go => ../../..

replace github.com/qdxiao/pi-go/adapters/jsonschema => ../../../adapters/jsonschema
