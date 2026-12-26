module github.com/onlyboxes/onlyboxes/worker/worker-docker

go 1.24.0

require (
	github.com/onlyboxes/onlyboxes/api v0.0.0
	github.com/onlyboxes/onlyboxes/pkg/configsource v0.0.0
	github.com/onlyboxes/onlyboxes/pkg/volume v0.0.0
	github.com/onlyboxes/onlyboxes/pkg/workerbase v0.0.0
)

require (
	github.com/BurntSushi/toml v1.5.0 // indirect
	github.com/aws/aws-sdk-go-v2 v1.41.5 // indirect
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.7.8 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.19.13 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.4.21 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.7.21 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.4.22 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.7 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/checksum v1.9.13 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.13.21 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/s3shared v1.19.21 // indirect
	github.com/aws/aws-sdk-go-v2/service/s3 v1.97.3 // indirect
	github.com/aws/smithy-go v1.24.2 // indirect
	golang.org/x/net v0.48.0 // indirect
	golang.org/x/sys v0.39.0 // indirect
	golang.org/x/text v0.32.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20251202230838-ff82c1b0f217 // indirect
	google.golang.org/grpc v1.79.1 // indirect
	google.golang.org/protobuf v1.36.10 // indirect
)

replace (
	github.com/onlyboxes/onlyboxes/api => ../../api
	github.com/onlyboxes/onlyboxes/pkg/configsource => ../../pkg/configsource
	github.com/onlyboxes/onlyboxes/pkg/volume => ../../pkg/volume
	github.com/onlyboxes/onlyboxes/pkg/workerbase => ../../pkg/workerbase
)
