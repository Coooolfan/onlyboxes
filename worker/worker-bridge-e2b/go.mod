module github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b

go 1.24.0

require (
	connectrpc.com/connect v1.19.1
	github.com/onlyboxes/onlyboxes/api v0.0.0
	github.com/onlyboxes/onlyboxes/pkg/configsource v0.0.0
	github.com/onlyboxes/onlyboxes/pkg/workerbase v0.0.0
	google.golang.org/grpc v1.79.1
	google.golang.org/protobuf v1.36.10
)

require (
	github.com/BurntSushi/toml v1.5.0 // indirect
	golang.org/x/net v0.48.0 // indirect
	golang.org/x/sys v0.39.0 // indirect
	golang.org/x/text v0.32.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20251202230838-ff82c1b0f217 // indirect
)

replace (
	github.com/onlyboxes/onlyboxes/api => ../../api
	github.com/onlyboxes/onlyboxes/pkg/configsource => ../../pkg/configsource
	github.com/onlyboxes/onlyboxes/pkg/workerbase => ../../pkg/workerbase
)
