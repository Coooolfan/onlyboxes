# Shared Linux Volume Engine

`pkg/volume` implements host-side S3-backed persistent volume management (`nbdkit` + `s3backer` + Linux NBD + `ext4`) shared across Linux Workers:

- `worker-docker` links `pkg/volume` directly as a Go package.
- `worker-boxlite` compiles and embeds `./cmd/onlyboxes-volume` on Linux targets via `build.rs`.

Linux builds embed the architecture-matched native tools archive in `assets/linux_<arch>.tar.gz`. To rebuild the checked-in archives with Docker Buildx, run `./assets/build-runtime.sh amd64` and `./assets/build-runtime.sh arm64` from this directory.
