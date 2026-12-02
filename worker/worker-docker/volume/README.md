# Native storage bundle

Linux builds embed the architecture-matched archive in `internal/volume/assets`. `go build ./cmd/worker-docker` produces the deployable binary. The build-time Dockerfile compiles s3backer and collects nbdkit, the NBD client, filesystem utilities, their ELF loader, shared libraries and license notices. To refresh the checked-in inputs, run `./volume/build-runtime.sh amd64` and `./volume/build-runtime.sh arm64` from the Worker project with Docker Buildx available.
