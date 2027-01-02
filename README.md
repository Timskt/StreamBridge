# StreamBridge 流桥

StreamBridge 将一台或多台 RTSP 摄像机接入 GB28181 平台，也能提供鉴权 RTSP 拉流和主动发布。每个来源同时只拉一条流，原画按需封装一次 MPEG-PS。各平台和设备独立注册、点播和发送 RTP，使用各自的媒体队列、SSRC 和序号。

单个 Go 可执行文件即可转发 H.264、H.265 和可选的 G.711 A-law/μ-law，保留摄像机原始编码、分辨率和帧率。GB 信令走 SIP/UDP，媒体可用 PS/RTP over UDP 或由网关主动连接的 TCP。原画转发无需 FFmpeg、数据库或 Node.js。

所有平台都以低占用、高性能和连续出流为约束。原画路径单次拉流、共享 PS/素材、音频直通、慢目标隔离和有界缓存，滤镜、拼接、录像、AI、脚本和工业适配器按需启动。性能验收同时记录 CPU、RSS/PrivateBytes、Go heap、runtime sys、GC、goroutine、线程、句柄/FD、socket、首帧、延迟、停顿、吞吐、网络带宽、FFmpeg 子进程以及长时间增长趋势，不能用单点 RSS 或平均值代替峰值和回收后基线。分层预算、零拷贝所有权、背压策略和主动探索清单见[架构与性能](docs/architecture.md)。

[多平台部署与排障](docs/operations.md) · [架构与低配调优](docs/architecture.md) · [配置字段与版本](docs/configuration-matrix.md) · [协议矩阵](docs/protocol-matrix.md) · [日历定时](docs/calendar-schedule.md) · [实时控制台](docs/live-console.md) · [数字视角](docs/digital-view.md) · [实测与复测步骤](docs/verification.md) · [持续验收清单](docs/acceptance-checklist.md)

标准版可从素材库创建独立频道，配置节目、时钟与多路输出。画质增强按模板启用，同一来源使用相同处理方案时复用编码器。[素材直播与节目编排](docs/virtual-live.md) · [自适应画质增强](docs/adaptive-image-enhancement.md) · [工作台布局](docs/web-design-system.md)

Standard 工作台可导出脱敏网关配置、暂停的工作流和选定素材。目标实例先预检，再保存和应用。[可移植业务方案包](docs/solution-bundles.md)

## 下载与快速上手

按系统和处理器选择 Linux amd64、arm64、ARMv7，Windows amd64 或 macOS Intel、Apple 芯片的安装包。每个包都包含程序、配置示例、中文文档、部署模板和许可文件。校验同一次构建的 `SHA256SUMS` 后解压。版本标签生成公开发行包，开发构建在对应工作流的 Artifacts 中提供，下载开发构建需登录 GitHub。[发行版本](https://github.com/Timskt/StreamBridge/releases) · [开发构建](https://github.com/Timskt/StreamBridge/actions/workflows/ci.yml)

| 版本 | 包名后缀 | 适用场景 |
| --- | --- | --- |
| Standard | 无 | 中文工作台、ONVIF、滤镜、拼接、MQTT、SRT、WHIP/WebRTC、录像、可选内存历史索引和有界工作流核心 |
| Lite-Web | `-lite-web` | 原画转发、中文工作台、实时状态、兼容性提示、浏览器预览和截图 |
| Lite | `-lite` | 无界面原画转发，用 YAML、诊断文件和日志管理 |

三版均支持 GB 与 RTSP 输出、热更新、断线重连、主备切换、定时注册、升级和回滚。配有独立备用地址时，持续收到预测帧却无法出画也会触发换路。启用像素滤镜、多画面或 JPEG 截图时需在主机另装 FFmpeg。[主备切换和首画等待](docs/source-recovery.md)

在解压目录打开终端。Windows PowerShell 将 `./streambridge` 换成 `.\streambridge.exe`。Lite 用户直接修改 YAML，然后从第 3 步开始。

1. 从新文件开始，或先将 `configs/gateway.example.yaml` 复制为 `configs/gateway.local.yaml`。示例含两路摄像机、每路两个目标，保留需要的项。终端执行以下命令进入独立编辑模式。

   ```sh
   ./streambridge edit --config configs/gateway.local.yaml
   ```

2. 在终端显示的本机地址用临时编辑码登录。添加摄像机，地址填 `${CAMERA_RTSP_URL}`。接 GB 时，设置 SIP 监听地址和平台可达的通告 IPv4，在摄像机下添加目标。按平台分配值填写服务器、设备和通道 ID，用户名和密码用 `${GB28181_USERNAME}`、`${GB28181_PASSWORD}` 等环境变量引用。只需 RTSP 时，添加路径或主动发布地址即可。
3. 校验并保存，按 Ctrl+C 退出编辑器。为实际运行网关的账户设置引用的环境变量。下列命令先展开变量并检查本地配置，再启动网关。工作台默认关闭，需要查看状态时在 `run` 命令末尾添加 `--web`。

   ```sh
   ./streambridge validate --config configs/gateway.local.yaml
   ./streambridge doctor --config configs/gateway.local.yaml
   ./streambridge run --config configs/gateway.local.yaml
   ```

4. 接 GB 时，在平台上确认设备已注册并发起点播。纯 RTSP 模式用支持交错 TCP 的客户端打开配置的路径。观察目标会话数、写出帧率和队列，再在播放器上确认首个可解码画面、持续动作和音频。标准版和 Lite-Web 使用 `run --web` 时，可在「运行状态」预览摄像机画面、查看告警和下载诊断。浏览器在本地解码视频，支持情况取决于系统和浏览器。[部署与运维](docs/operations.md)

## 现场改配置与定位停帧

随网关启动工作台后，查看流拓扑和逐次点播时间线。改动可先试运行检查本机条件，再保存并应用。历史面板在本地加密保留最近 8 份、合计最多 4 MiB 的保存前版本，进程重启后仍可查看和恢复。仅调整一个目标时，该目标重新注册，同一摄像机的其他点播继续。更改源参数会重建该源及所有关联目标。修改全局 SIP 或 RTP 设置需重启网关。

三版均可在无界面的服务中启用 `--watch` 和 `--diagnostics-file`。下面的命令每两秒检查配置，并在当前可写目录保留滚动诊断。日志和告警可区分等待首帧、输入停帧及首帧后停止写出。低帧率或长 GOP 输入可用 `--stall-seconds` 调整告警阈值。

```sh
./streambridge run --config configs/gateway.local.yaml --watch --diagnostics-file gateway.diagnostics.json
```

`doctor` 提供脱敏的配置、网络接口、磁盘和 FFmpeg 能力摘要。未写 `schema_version` 的旧 YAML 按 v1 读取，显式迁移用 `./streambridge migrate --config configs/gateway.local.yaml --out configs/v1.local.yaml`。先检查输出并校验，再让服务改用新文件。程序拒绝高于当前版本的配置。

`./streambridge update --config configs/gateway.local.yaml` 下载对应架构和版本类型的正式发行包，并在替换前校验配置。手工回退用 `./streambridge rollback`，切换后重启服务。systemd 和 Windows 服务可启用注册、输入帧增长和服务健康验收。[受管升级与自动回退](docs/update.md) · [限额事件日志](docs/logging.md) · [CPU 准入与恢复](docs/cpu.md)

标准版还提供 test-source，可在本机生成带 Bearer 认证的动态 MJPEG 测试流，用于浏览器预览、弱网和持续变化帧检查。图案包括运动、彩条、网格、校准图、渐变和帧号时间码，帧头提供帧序号与时间码。也可以用 `--frames-dir` 循环 PNG/JPEG，或用 `--video` 将素材目录中的已校验视频在启动时预转换成最多 64 张共享帧。本地 `/telemetry.json` 用于观察帧计数。详细边界见 `docs/test-source.md`。

## 一台摄像机推送到两个设备

以下为可独立校验的 YAML，采用文档示例地址。将地址和标识替换为现场值，并为两个目标分别提供认证变量。平台使用独立媒体服务器时，按目标配置 `media_ips`。

```yaml
sip:
  listen_address: 0.0.0.0:5060
  advertised_ip: 192.0.2.10
sources:
  - id: north-gate
    url: ${CAMERA_RTSP_URL}
    rtsp_transport: tcp
    targets:
      - id: main-site
        server: 198.51.100.10:5060
        server_id: "34020000002000000001"
        domain: "3402000000"
        device_id: "34020000001320000001"
        channel_id: "34020000001320000001"
        username: ${GB28181_USERNAME}
        password: ${GB28181_PASSWORD}
      - id: second-site
        server: 198.51.100.10:5060
        server_id: "34020000002000000001"
        domain: "3402000000"
        device_id: "34020000001320000002"
        channel_id: "34020000001320000002"
        username: ${GB28181_B_USERNAME}
        password: ${GB28181_B_PASSWORD}
```

- 每个 `sources[]` 对应一次独立拉流。给同一流增加目标时，向该项的 `targets` 中追加。平台同时点播两次时，上行带宽约为单路的两倍，另需预留关键帧突发和协议开销。[完整示例](configs/gateway.example.yaml)
- `registration_id` 默认取 `device_id`，用于 SIP 注册 AOR、Contact 和本地 From。`username` 用于 Digest。相同注册服务器上，不同目标的注册、设备和通道标识要避免交叉重复。单个目标的三项可以相同。
- `stream_mode` 默认为 `auto`，等待携带参数集的随机访问帧。按需接入可设 `on_demand: true`。低配机器可限制每路会话数、队列帧数、字节预算和排队时长。实测数据、延迟和内存估算见[架构与性能](docs/architecture.md)。
- 使用独立且有 PTZ 权限的 ONVIF 账号启用可选云台控制，启用后该源下的 GB 目标都可下发控制。网关将 MANSCDP DeviceControl 的 PTZCmd 转换为水平、垂直、斜向移动、变焦和停止。预置位、录像、报警、布防、聚焦和光圈等返回明确错误。信令、媒体、控制和验证范围见[协议与兼容性矩阵](docs/protocol-matrix.md)。

## RTSP 输出与滤镜

下面的配置在本机提供鉴权 RTSP 路径，首次访问时连接摄像机，空闲后自动释放。按需将 `rtsp_outputs` 合并到上面已有摄像机即可同时输出 GB 和 RTSP。主动发布时另加一条 `publish_url: ${RTSP_PUBLISH_URL}`，对端需支持 ANNOUNCE 和 RECORD。

```yaml
schema_version: 1
rtsp_listen: 127.0.0.1:8554
sources:
  - id: north-gate
    url: ${CAMERA_RTSP_URL}
    on_demand: true
    rtsp_outputs:
      - path: /north/main
        username: ${RTSP_VIEWER_USERNAME}
        password: ${RTSP_VIEWER_PASSWORD}
```

标准版可为每个目标选择原画或一个滤镜模板。同源同模板只编码一次，输出 H.264 和可选的 G.711。工作台可调整图层、中文水印、动态数据、遮罩、定时场景和编码参数。持续遮罩放在永久图层，切换后用处理版预览核对。SRT 原画发布 H.264/H.265 视频和可选 G.711 私有 MPEG-TS 映射，WHIP 原画发布 H.264/H.265 视频和可选 8 kHz 单声道 G.711。接收端限制见[协议矩阵](docs/protocol-matrix.md)。本地循环录像和事件录像订阅源的编码单元，使用独立的 PS 文件。需要分别检查各输出与录像的画面范围。[输出与隐私边界](docs/architecture.md#隐私边界)

源码另带只读多节点巡检工具和按需运行的 Modbus TCP、OPC UA 数据采集器。它们可部署在运维机或数据采集端。[节点巡检](https://github.com/Timskt/StreamBridge/tree/main/tools/fleet) · [工业数据叠加](https://github.com/Timskt/StreamBridge/tree/main/tools/telemetry)

## 从源码构建

需要 Go 1.26 或更新版本。以下命令从仓库根目录运行，`-race` 需要支持竞态检测的 Go 环境与 C 工具链。发行包使用 `CGO_ENABLED=0`。

```sh
go test ./...
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o bin/streambridge ./cmd/gateway
./bin/streambridge version
```

在支持 Bash、tar、zip、Python 3 和 sha256sum 或 shasum 的主机上运行 `./scripts/package.sh` 可构建 6 个系统架构组合的标准版、Lite-Web 和 Lite 版，共 18 个包和一份校验清单。每包包含针对实际 Go 模块依赖生成的 CycloneDX 1.5 SBOM（`sbom.cdx.json`）。单独打包可执行 `./scripts/package.sh linux-armv7-lite`，默认写到 `dist/packages/`，清单只覆盖该次生成的文件。自行编译 Lite 版时在 `go build` 后添加 `-tags lite`，编译 Lite-Web 版时添加 `-tags liteweb`。GitHub Actions 在 push 和 PR 时测试及打包，推送 `v*` 版本标签且测试与校验全部通过时创建或更新对应 Release。

嵌入式 Ubuntu 可按 CPU 架构选择 Linux 二进制。FreeRTOS 方向提供独立的 C 语言 PS 到多目标 RTP 分包原型，主机测试覆盖最大输入和慢端隔离。RTSP、SIP、板级网络栈与调度仍需单独移植。[原型说明](https://github.com/Timskt/StreamBridge/tree/main/prototype/freertos)

## 许可

项目采用 MIT 许可证。依赖版本及许可类型列于第三方通知。[项目许可](LICENSE) · [第三方通知](THIRD_PARTY_NOTICES.md)
