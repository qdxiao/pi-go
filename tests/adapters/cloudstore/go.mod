module github.com/qdxiao/pi-go/tests/adapters/cloudstore

go 1.23.7

require (
	github.com/aliyun/alibabacloud-oss-go-sdk-v2 v1.1.0
	github.com/aws/aws-sdk-go-v2 v1.36.3
	github.com/aws/aws-sdk-go-v2/service/s3 v1.78.0
	github.com/qdxiao/pi-go v1.0.0-rc.1
	github.com/qdxiao/pi-go/adapters/cloudstore v1.0.0-rc.1
)

require (
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.6.10 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.3.34 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.6.34 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.3.34 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.12.3 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/checksum v1.6.2 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.12.15 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/s3shared v1.18.15 // indirect
	github.com/aws/smithy-go v1.22.2 // indirect
	golang.org/x/time v0.4.0 // indirect
)

replace github.com/qdxiao/pi-go => ../../..

replace github.com/qdxiao/pi-go/adapters/cloudstore => ../../../adapters/cloudstore
