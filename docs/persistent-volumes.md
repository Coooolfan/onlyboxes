# Persistent terminal workspaces

Deploy the Linux amd64 or arm64 `worker-docker` or `worker-boxlite` binary on the sandbox host. Both Workers share the `pkg/volume` storage engine, which embeds `nbdkit`, the `s3backer` plugin at commit `76bab1493018e3388bf4da7ec714adb02ddd1d74`, the NBD client, and `ext4` filesystem tools. On first use it unpacks its native tools into a private directory under `/var/lib/onlyboxes/volumes`. A detached supervisor process manages each active volume.

Run the Worker with Linux mount and block-device privileges and provide free kernel NBD devices:
- **Docker**: the Docker daemon must see the Worker's mount at the same host path. When running the Worker in a container, bind `/var/lib/onlyboxes/volumes` there with shared mount propagation.
- **BoxLite**: the host requires KVM, and the BoxLite home and runtime directories must be traversable by the BoxLite jailer.

Configure the service manager to preserve volume supervisors across Worker process restarts (for systemd, use a Worker service drop-in with `KillMode=process`). Drain active volumes before stopping the hosting container or shutting down the host.

Set `WORKER_PERSISTENT_VOLUME_ENABLED=true` on each Worker that should handle volumes. The default is `false`. An enabled Worker must run as root with effective `CAP_SYS_ADMIN` and exits if its startup checks fail or it cannot receive and install the Console storage settings.

Configure the persistent storage backend on Console. Console supplies the settings during the authenticated Worker handshake. Use a TLS-protected gRPC connection across untrusted networks.

| Console environment variable | Value |
| --- | --- |
| `CONSOLE_VOLUME_ENDPOINT` | S3 base URL, e.g. `https://s3.us-east-1.amazonaws.com/` |
| `CONSOLE_VOLUME_BUCKET_NAME` | Existing S3 bucket |
| `CONSOLE_VOLUME_AK`, `CONSOLE_VOLUME_SK` | S3 access key ID and secret |
| `CONSOLE_VOLUME_SIZE` | Fixed logical volume capacity, e.g. `1G` |
| `CONSOLE_VOLUME_PREFIX` | Optional object key prefix within the bucket, e.g. `sandbox/prod`. Defaults to `onlyboxes`. |
| `CONSOLE_VOLUME_REGION` | Optional signing region. Workers use virtual-host addressing when set and path-style addressing when omitted. |

The endpoint must be reachable from the Worker. For OSS, use a same-region internal endpoint and the corresponding signing region and virtual-host addressing. Give the credentials permission to list the bucket and read, write, and delete objects under its volume prefixes. The block size is 64 KiB and the cache holds 1024 blocks.

## Create and use a volume

Create the volume with `POST /api/v1/volumes` on Console. Use the account's execution token and send `{"volume_id":"project"}`. Console dispatches initialization to a Worker with persistent storage configured. Poll `GET /api/v1/volumes/project` until the status is `ready`.

Submit a terminal command using the account's usual authentication:

```json
{"volume_id":"project","command":"pwd && echo ready > state.txt"}
```

The initial working directory is `/workspace`. Subsequent commands can use the returned session ID. Once the session expires and the Worker finishes synchronization and release, a new Docker or BoxLite session can request the same workspace. Use the same Console account and `volume_id`, omit the old `session_id`, and point both Workers at the same bucket and volume settings. Create the volume once. Console checks that the previous Worker has released the volume before admitting a new session.

## Inspect and retire

The object prefix is `<CONSOLE_VOLUME_PREFIX>/<sha256>/`, where the digest covers the UTF-8 string `obx:<account_id>:<volume_id>`. Set the prefix before creating volumes. Changing it leaves existing data at the original prefix. While mounted, `/var/lib/onlyboxes/volumes/active/<sha256>/stats` reports `s3backer` block and object request statistics. Worker logs report mount and synchronization times. A synchronization failure keeps the storage process and the session capacity reservation. The Worker retries cleanup on its janitor interval.

Use `DELETE /api/v1/volumes/project` to remove the volume and its objects. Console checks that the volume is idle and blocks new mounts while the Worker removes objects under its exact prefix. With bucket versioning enabled, historical object versions follow the bucket's retention policy.
