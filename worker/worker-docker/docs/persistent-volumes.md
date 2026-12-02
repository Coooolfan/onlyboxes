# Persistent terminal workspaces

Deploy the Linux amd64 or arm64 `worker-docker` binary on the Docker daemon host. It embeds nbdkit, the s3backer plugin at commit `76bab1493018e3388bf4da7ec714adb02ddd1d74`, the NBD client and filesystem tools. On first use it unpacks its native tools into a private directory under `/var/lib/onlyboxes/volumes`. A child process of the same executable manages each active volume. Docker is used for the sandbox.

Run the Worker with Linux mount and block-device privileges and provide free kernel NBD devices. The Docker daemon must see the Worker’s mount at the same host path. When running the Worker in a container, bind `/var/lib/onlyboxes/volumes` there with shared mount propagation. Configure the service manager to preserve volume supervisors across Worker process restarts (for systemd, use a Worker service drop-in with `KillMode=process`). Drain active volumes before stopping the hosting container or shutting down the host.

Set `WORKER_VOLUME_CONFIG_DIR` to an absolute directory on the Docker daemon host. Protect it with mode 0700. The endpoint must be reachable from the Worker.

| File | Contents |
| --- | --- |
| `endpoint` | S3 base URL ending in a slash, e.g. `https://s3.us-east-1.amazonaws.com/` |
| `bucket` | Existing bucket name |
| `access` | One `accessID:accessKey` line, mode 0600 |
| `size` | Logical volume capacity, e.g. `1G`. Use the same settings on every Worker. |
| `region` | Optional signing region |
| `vhost` | Optional virtual-host addressing flag for s3backer |

For OSS, use a same-region internal endpoint and the corresponding signing region and virtual-host addressing. Give the Worker access to list the bucket and read, write and delete objects under its volume prefixes. The block size is 64 KiB and the cache holds 1024 blocks.

## Provision and use

Set the same environment variables in the operator's shell. Provision using the Console account ID and the volume name that the caller will send.

```sh
worker-docker volume provision "$ACCOUNT_ID" project
```

Submit a terminal command using the account's usual authentication.

```json
{"volume_id":"project","command":"pwd && echo ready > state.txt"}
```

The initial working directory is `/workspace`. Subsequent commands can use the returned session ID. Once the session expires and the Worker finishes synchronization and release, a new Docker or BoxLite session can request the same workspace. Use the same Console account and `volume_id`, omit the old `session_id`, and point both Workers at the same bucket and volume settings. Provision the volume once with either Worker. When several clients share a volume, serialize new session creation across Workers. A Worker disconnect requires confirmation of the old writer's release before handoff.

## Inspect and retire

The object prefix is `onlyboxes/<sha256>/`, where the digest covers the UTF-8 string `obx:<account_id>:<volume_id>`. While mounted, `/var/lib/onlyboxes/volumes/active/<sha256>/stats` reports s3backer block and object request statistics. Worker logs report mount and synchronization times. A synchronization failure keeps the storage process and the session capacity reservation. The Worker retries cleanup on its janitor interval.

To decommission a volume, stop new requests for it and confirm release on the owning Worker. Delete objects only under that volume's exact prefix using the bucket's management interface. With bucket versioning enabled, object versions follow the bucket's retention policy.
