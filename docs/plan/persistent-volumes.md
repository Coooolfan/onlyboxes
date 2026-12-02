# 沙盒持久化卷方案

## 背景

用户创建沙盒时可以指定持久化卷。无论 Console 将任务派发给哪台 Worker，沙盒都在 `/workspace` 访问该卷。卷的生命周期独立于沙盒，沙盒空闲销毁后仍保留数据。稍后创建的新沙盒可以在另一台 Worker 上挂载同一个卷。每个卷同一时刻只供一个沙盒访问，业务侧保证单写者。

`/workspace` 是持久化边界。命令可以同时读写卷内外的路径，卷外的数据、运行中的进程和已有会话仍随原沙盒生命周期处理。已有 terminal session 路由固定在原 Worker，卷的漂移发生在旧沙盒释放卷之后的新沙盒创建流程中。 [Console 会话恢复](CONSOLE_SESSION_RECOVERY_PLAN.zh-CN.md)

## 决策

### 首版由 Worker 管理本机挂载

首版以 `worker-docker` 和 S3 兼容后端为目标，优先验证阿里云 OSS。部署方提供对象存储和访问凭据，Onlyboxes 根据带账号作用域的卷 ID 完成派发和本机挂载。卷置备与删除使用独立流程。已格式化的卷在之后的挂载中复用同一个文件系统。

Worker 负责获取卷、同步和释放。获取成功后才能创建使用该卷的沙盒，释放完成后才能确认交接。外置组件如果承担这些操作，也需要提供可确认、可重试的同步结果。首版把存储实现封装在 Worker 内部，等出现独立运维或接入其他后端的需求时，再评估外置接口或 webhook。异步通知可以用于观察生命周期事件。

### 存储链路

```text
S3 兼容桶中的卷前缀
  ↔ nbdkit + s3backer
  ↔ 本机 Unix socket + Linux NBD 设备
  ↔ ext4 宿主机目录
  ↔ Docker bind mount
  ↔ 沙盒 /workspace
```

Worker 以独立进程运行 nbdkit 和 s3backer，通过本机 Unix socket 把块设备接入 Linux 内核，Go 或 Rust 代码负责进程和挂载生命周期。卷漂移时，新节点重建自己的设备和挂载点。文件系统语义由 ext4 提供。NBD 模式直接提供块设备，s3backer 的 FUSE 模式则提供一个需要再挂载的磁盘映像文件。上游将 NBD 模式标为实验特性，首版用固定版本做集成验证。 [s3backer NBD 文档](https://github.com/archiecobbs/s3backer/blob/master/README_nbd.md) · [Fly.io 的 Sprites Block Device](https://fly.io/blog/sprites-block-device/)

以 **64 KiB 块、64 MiB 块缓存**作为首版验证基线，保留 ext4 日志。生产部署要求 Worker 与 OSS 同地域并使用 S3 兼容内网端点。S3 凭据由宿主机侧管理，传给沙盒的是卷目录。 [OSS 的 S3 兼容端点](https://www.alibabacloud.com/help/en/oss/developer-reference/use-aws-sdks-to-access-oss)

### 挂载、同步与交接

1. Console 向支持持久化卷的 Worker 派发新沙盒请求。Worker 获取卷，启动 s3backer，将已有 ext4 挂到受控的宿主机目录，再创建沙盒并把目录映射到 `/workspace`。
2. 沙盒执行正常读写。s3backer 在后台上传脏块，Worker 按需对挂载点执行 `syncfs`，例如通过 Linux 的 `sync -f`。命令返回和同步完成分别记录。
3. 沙盒空闲销毁时先停止写入，再同步和卸载 ext4，断开 NBD，正常退出 s3backer。全部完成后确认释放，下一次创建沙盒时可以在另一台 Worker 重新获取卷。

同步或卸载失败时，卷仍处于待释放状态。Worker 失联或超时只能说明当前状态未知，交接需等到确认旧实例已失去写入能力。s3backer 的 mount token 能发现已有挂载。当前实现通过对象请求读取和写入标记，无法替代对旧写入者的隔离。异常接管需要单独设计和验证。 [s3backer 的 mount token 实现](https://github.com/archiecobbs/s3backer/blob/76bab1493018e3388bf4da7ec714adb02ddd1d74/http_io.c#L1244)

## 发现

### 相同工作负载的耗时

使用 Onlyboxes `web` 项目和同一份锁文件，运行 Node.js 24.21.0 与 npm 11.19.0，存储实验使用 s3backer `76bab14`。先预热 npm 下载缓存，再计时离线 `npm install` 和完整的 `npm run build`。安装后的同步单独计时。同次挂载构建在安装并同步之后运行。重挂后首次构建使用新的 NBD 连接和 s3backer 进程。以下均为秒，除 RainS3 外取三轮中位数。

| 环境 | 安装返回 | 安装后额外同步 | 同次挂载构建 | 重挂后首次构建 |
| --- | ---: | ---: | ---: | ---: |
| Mac 裸机 | 1.35 | — | 2.32 | — |
| 本机 OrbStack 本地盘 | 1.42 | 1.70 | 2.46 | — |
| 本机 OrbStack → Silo，64 KiB | 1.30 | 2.05 | 2.47 | 3.04 |
| 本机 OrbStack → Silo，4 KiB | 1.25 | 28.84 | 4.40 | 7.78 |
| 本机 OrbStack → RainS3 公网，64 KiB，单轮 | 1.55 | 201.95 | 220.13 | 112.47 |
| 本机 OrbStack → OSS 公网，64 KiB | 1.35 | 184.87 | 106.45 | 108.98 |
| 杭州 ECS 本地 ext4 | 8.67 | 0.71 | 25.31 | — |
| 杭州 ECS → OSS 内网，64 KiB | 9.12 | 3.67 | 25.38 | 35.54 |

本地 Silo 把块从 4 KiB 改为 64 KiB 后，安装和同步期间的 PUT 中位数从约 50,300 降到约 3,100。该结果支持以 64 KiB 为起点，更大的块和其他缓存参数仍需用实际负载验证。

杭州 ECS 内网的安装到同步完成用时 12.73 秒，本机公网用时 186.19 秒。安装返回时间受本机缓存和 CPU 影响。同次挂载的构建及随后的同步，在内网每轮只有 1 次 OSS GET，在本机公网约有 1,558 次 GET。内网重挂后约有 1,816 次 GET，首次构建约增加 10 秒。公网构建三轮为 106–187 秒。两台机器的 CPU 和网络不同，应用耗时反映各自部署路径的总体成本。

单独测量 64 KiB 对象的请求耗时，每条路径取 20 次的中位数。

| 路径 | GET | PUT |
| --- | ---: | ---: |
| 杭州 ECS → OSS 内网 | 13.85 ms | 19.80 ms |
| 同一台杭州 ECS → OSS 公网端点 | 19.37 ms | 30.27 ms |
| Mac → OSS 公网，默认路由 | 179.24 ms | 354.38 ms |
| Mac → OSS 公网，绑定物理网卡 | 169.38 ms | 191.25 ms |

同台 ECS 切换端点时，单次 GET 和 PUT 分别增加约 6 ms 和 10 ms。远端网络访问会把单次请求的延迟和抖动放大到数千次块操作上。Mac 的完整 npm 测试使用默认路由，绑定物理网卡只测了对象请求。

### 挂载与数据完整性

- **跨主机交接通过。** 同一 OSS 卷从杭州 ECS 移交给本机 OrbStack Linux，再移回 ECS。旧挂载仍占用时，第二次挂载被拒绝。正常释放后，新节点读回原始数据并完成新增、重命名和删除，移回 ECS 后校验了内容、权限、软链接和硬链接。测试覆盖手动正常交接，两台同地域 Worker 的自动派发与故障接管仍待验证。
- **Docker 宿主机挂载通过。** 在 Linux 宿主机先将 OSS 卷挂为 ext4，普通非 root 容器用 bind mount 访问 `/workspace`。销毁容器、卸载并重新挂载 OSS，再创建新容器后，内容、权限和链接均校验通过。测试直接调用 Docker，Worker 编排属于集成工作。 [Docker bind mount 文档](https://docs.docker.com/engine/storage/bind-mounts/)
- **BoxLite 的宿主目录挂载通过 macOS 原生测试。** BoxLite 0.15.0 在 Apple M4 上用 VirtioFS 把本地目录传给两个先后创建的沙盒。内容和链接均校验通过。沙盒内的 `0640` 权限通过宿主文件的扩展属性保留，macOS 上的文件权限显示为 `0600`。 [BoxLite 0.15.0 运行时文档](https://pypi.org/project/boxlite/0.15.0/)
- **BoxLite 的 OSS 全链路仍待验证。** 在 Ubuntu ARM64 嵌套 KVM 环境中，BoxLite 0.10.0 和 0.15.0 都卡在微虚拟机启动阶段。0.15.0 无卷对照也触发 `SIGSYS`，临时关闭 seccomp 的诊断仍出现 `libkrunfw.so.5` 加载失败。同一环境的 Linux 宿主机能够挂载 OSS ext4。macOS 原生 BoxLite 已验证的输入是本地目录。`worker-boxlite` 当前依赖 BoxLite 0.10.0。 [Worker 依赖](../../worker/worker-boxlite/Cargo.toml)

### 对象版本与快照

一个数据对象对应一个块位置。覆盖写会更新该位置的对象，全零块可以删除对象并按零读取。S3 Versioning 即使开启，也只记录各对象自己的历史版本。一次卷同步将脏块写回，没有产生把各块版本绑定在一起的卷级快照。按同步点恢复或时间旅行需要单独的快照机制。 [s3backer 对象布局](https://github.com/archiecobbs/s3backer#readme) · [S3 Versioning](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Versioning.html)

## worker-docker 集成验收

两台本机 OrbStack Debian Linux 节点各运行独立的 Docker daemon 和 Worker，共用 Console 与 Silo 的 S3 兼容桶。通过 `POST /api/v1/commands/terminal` 创建沙盒后，重发相同的 `request_id` 返回原会话和原结果，写入只执行一次。未置备的卷和已被另一台 Worker 挂载的卷均在创建沙盒前被拒绝。

租约到期后，Worker 删除沙盒、同步 ext4、卸载并断开 NBD。注入同步失败时，两台 Worker 上的新沙盒请求均被拒绝。恢复同步后，清理重试成功，另一台 Worker 读回了文件、权限、软链接和硬链接。将卷再交回后，重命名和删除也得到保留。原沙盒的 `/tmp` 文件随沙盒销毁。

下表为同一份 web 项目和 npm 锁文件的一轮测量。沙盒使用 1 GiB 内存、1 CPU，卷容量为 1 GiB，块大小为 64 KiB，s3backer 块缓存为 64 MiB。

| 阶段 | 耗时 |
| --- | ---: |
| 下载缓存已预热的离线 npm install，308 个包 | 2.368 s |
| 安装返回后额外执行 sync -f | 5.921 s |
| 同次挂载 npm run build | 8.501 s |
| 另一台 Worker 获取并挂载该卷 | 0.308 s |
| 重挂后首次 npm run build | 9.887 s |

重挂到首次构建结束期间，s3backer 记录了 1,647 次 GET 和 9 次 PUT，平均耗时分别为 10 ms 和 28 ms。以上 Worker 编排数据来自本机 Silo。前文的 OSS 内网数据来自存储链路实验。异常接管、卷级快照、NFS 和 BoxLite 的 OSS 链路仍属独立验证范围。 [部署与卷置备](../../worker/worker-docker/docs/persistent-volumes.md)

## Docker 与 BoxLite 的卷交接验收

在同一台 Linux amd64 KVM 主机上运行 SeaweedFS 4.56，以 `weed mini` 提供 S3 兼容端点。使用 `worker-boxlite volume provision` 为测试账号置备一个卷，随后通过两种 Worker 的终端会话后端访问同一 `/workspace`。每次切换前均确认原 Worker 已释放卷租约。

| 会话 | 操作与结果 |
| --- | --- |
| Docker | 写入内容为 `docker` 的文件 `state`，设为 `0640`，并创建指向它的符号链接 `link`。 |
| BoxLite | 通过 `link` 读到 `docker`，确认 `state` 权限为 `0640`，向文件追加 `-boxlite`。 |
| 新 Docker 会话 | 通过 `link` 读到 `docker-boxlite`，再次确认 `state` 权限为 `0640`。 |

此项验收覆盖同机、单写入方、正常释放后的双向交接。跨主机故障接管和 BoxLite 对接阿里云 OSS 仍待单独验证。
