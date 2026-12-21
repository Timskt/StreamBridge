# StreamBridge 流桥

现场自检可运行 ./streambridge doctor --config configs/gateway.local.yaml，输出脱敏的本机配置、网络接口、磁盘和 FFmpeg 能力摘要。升级时可加 --config configs/gateway.local.yaml，候选程序会先用该 YAML 执行本地校验，未通过就不会替换已安装程序。

StreamBridge 是一个用 Go 编写的 RTSP → GB28181 网关。每路摄像机只建立一条 RTSP 会话，音视频只封装一次 MPEG-PS。多个平台或同一平台的多个设备可同时点播，各自使用独立的 SIP 注册身份、媒体队列、SSRC 和 RTP 序号。

配置支持可选 schema_version 1，未指定版本的旧 YAML 按 v1 读取并补默认值。较新版本的配置会被拒绝，防止旧二进制静默忽略未知语义。

运行告警可通过可选的 Webhook POST JSON 通知，密钥使用 HMAC-SHA256 签名。Standard 版支持视频-only MPEG-TS over SRT，并可将同一来源写入有界本地循环录像和事件录像。工作台提示 HEVC/Main10、长 GOP、停帧和目标积压情况。工作台支持预览变更路径，升级命令可以在替换前验证候选程序和本地配置。

单个可执行文件即可运行，内置可选的中文配置与状态页。网关保留摄像机的编码、分辨率和帧率，原画转发不需要 FFmpeg。滤镜和截图可选使用本机 FFmpeg，不需要数据库或 Node.js。输入支持 H.264、H.265 和可选的 G.711 A-law/μ-law 音频。输出支持 SIP/UDP、PS/RTP over UDP 和网关主动连接的 TCP。

Standard、Lite-Web 和 Lite 均可沿用 GB28181、RTSP 输出和本地配置工作流。可选 SRT、WHIP 和本地录像只包含在 Standard 版。SRT 发布 H.264/H.265 MPEG-TS 视频，G.711 不随 SRT 发布。WHIP 首版发布 H.264 视频，不支持 H.265 或 G.711。录像使用单独的有界 PS 订阅，不启动额外解码器。Standard 版工作台可配置 SRT、WHIP 与录像。

## 下载与快速上手

按系统和处理器选择 Linux amd64、arm64、ARMv7，Windows amd64 或 macOS Intel、Apple 芯片的安装包。每个包都包含程序、配置示例、中文文档、部署模板和许可文件。校验同一次构建的 `SHA256SUMS` 后解压。版本标签生成公开发行包，开发构建在对应工作流的 Artifacts 中提供，下载开发构建需登录 GitHub。[发行版本](https://github.com/Timskt/StreamBridge/releases) · [开发构建](https://github.com/Timskt/StreamBridge/actions/workflows/ci.yml)

**标准版**适合现场配置、浏览器预览、ONVIF 云台控制、FFmpeg 滤镜、SRT、WHIP/WebRTC 和本地录像。可设置 `filter_max_workers` 限制同时运行的滤镜模板数，0 表示不限。**Lite-Web**包名带 `-lite-web`，保留工作台、实时状态、兼容性提示和浏览器预览，移除 ONVIF、MQTT、FFmpeg 滤镜、SRT、WHIP 和录像。截图需要本机另行提供 FFmpeg。**Lite**包名带 `-lite`，继续移除 Web 和 ONVIF，适合纯服务转发。三版均支持 RTSP/GB 转发、热更新、诊断文件、升级与回滚。

在解压目录打开终端。Windows PowerShell 将 `./streambridge` 换成 `.\streambridge.exe`。Lite 用户直接修改 YAML，然后从第 3 步开始。

1. 从新文件开始，或先将 `configs/gateway.example.yaml` 复制为 `configs/gateway.local.yaml`。示例含两路摄像机、每路两个目标，保留需要的项。终端执行以下命令进入独立编辑模式。

   ```sh
   ./streambridge edit --config configs/gateway.local.yaml
   ```

2. 打开终端显示的本机地址，用临时编辑码登录。先在「网络与日志」设置 SIP 监听地址和平台可达的通告 IPv4，再添加摄像机和至少一个 GB28181 目标。将摄像机完整地址、平台用户名和密码分别填为 `${CAMERA_RTSP_URL}`、`${GB28181_USERNAME}` 和 `${GB28181_PASSWORD}` 等环境变量引用。按平台分配值填写其余 ID 和服务器地址。
3. 校验并保存，按 Ctrl+C 退出编辑器。为实际运行网关的账户设置引用的环境变量。下列命令先展开变量并检查本地配置，再启动网关。工作台默认关闭，需要查看状态时在 `run` 命令末尾添加 `--web`。

   ```sh
   ./streambridge validate --config configs/gateway.local.yaml
   ./streambridge run --config configs/gateway.local.yaml
   ```

4. 在平台上确认设备已注册并发起点播。观察目标会话数、写出帧率和队列，再在播放器上确认首个可解码画面、持续动作和音频。标准版使用 `run --web` 时，可在「运行状态」预览摄像机画面、查看告警和下载诊断。浏览器在本地解码视频，支持情况取决于系统和浏览器。[部署与运维](docs/operations.md)

## 现场改配置与定位停帧

标准版随网关启动工作台后，依次点「校验」「保存配置」「应用配置」。仅调整一个目标时，该目标重新注册，同一摄像机的其他点播继续。更改源参数会重建该源及所有关联目标。修改全局 SIP 或 RTP 设置需重启网关。

两版均可在无界面的服务中启用 `--watch` 和 `--diagnostics-file`。下面的命令每两秒检查配置，并在当前可写目录保留滚动诊断。日志和告警可区分等待首帧、输入停帧及首帧后停止写出。低帧率或长 GOP 输入可用 `--stall-seconds` 调整告警阈值。

```sh
./streambridge run --config configs/gateway.local.yaml --watch --diagnostics-file gateway.diagnostics.json
```

正式发行后，可用 `./streambridge update` 安装对应系统、架构和版本类型的最新 Release，`./streambridge rollback` 换回前一个程序。完成后检查配置并重启服务。[热更新、诊断接口与升级](docs/operations.md#配置热更新)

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

## 从源码构建

需要 Go 1.26 或更新版本。以下命令从仓库根目录运行，`-race` 需要支持竞态检测的 Go 环境与 C 工具链。发行包使用 `CGO_ENABLED=0`。

```sh
go test ./...
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o bin/streambridge ./cmd/gateway
./bin/streambridge version
```

在支持 Bash、tar、zip 和 sha256sum 或 shasum 的主机上运行 `./scripts/package.sh` 可构建 6 个系统架构组合的标准版、Lite-Web 和 Lite 版，共 18 个包和一份校验清单。单独打包可执行 `./scripts/package.sh linux-armv7-lite`，默认写到 `dist/packages/`，清单只覆盖该次生成的文件。自行编译 Lite 版时在 `go build` 后添加 `-tags lite`，编译 Lite-Web 版时添加 `-tags liteweb`。GitHub Actions 在 push 和 PR 时测试及打包，推送 `v*` 版本标签且测试与校验全部通过时创建或更新对应 Release。

嵌入式 Ubuntu 可按 CPU 架构选择 Linux 二进制。FreeRTOS 需要另外适配运行时、网络栈、定时器及内存模型，目前发布目标为具备操作系统和套接字支持的主机。

## 许可

项目采用 MIT 许可证。依赖版本及许可类型列于第三方通知。[项目许可](LICENSE) · [第三方通知](THIRD_PARTY_NOTICES.md)
## RTSP 输出与滤镜

同一进程也可以提供本地鉴权 RTSP 拉流路径，或把原画、滤镜后的 H.264/H.265 和 G.711 主动发布到另一个 RTSP/RTSPS 地址。纯 RTSP 配置可以省略 SIP 块。path 与 publish_url 二选一，路径输出必须配置独立的用户名和密码。滤镜由标准版按需启动 FFmpeg，Lite 保留原画转发。
