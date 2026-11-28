# Contributing

Please open an issue describing the problem and a minimal reproducer before a large change. Small fixes and documentation improvements are welcome directly as pull requests.

Run `go test ./...` and `go vet ./...` before submitting. For pi-go, also run `go run ./tests/check` to cover independent adapter modules. Keep credentials, private session data, and generated artifacts out of commits. Describe the behavior change and verification in your pull request.
