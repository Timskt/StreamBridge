# StreamBridge 流桥

StreamBridge 是一个用 Go 编写的 RTSP → GB28181 网关。每路摄像机只建立一条 RTSP 会话，音视频只封装一次 MPEG-PS。多个平台或同一平台的多个设备可同时点播，各自使用独立的 SIP 注册身份、媒体队列、SSRC 和 RTP 序号。

单个可执行文件即可运行，内置可选的中文配置与状态页。网关保留摄像机的编码、分辨率和帧率，运行时无需 FFmpeg、数据库或 Node.js。输入支持 H.264、H.265 和可选的 G.711 A-law/μ-law 音频。输出支持 SIP/UDP、PS/RTP over UDP 和网关主动连接的 TCP。

## 下载与快速上手

按系统和处理器选择 Linux amd64、arm64、ARMv7，Windows amd64 或 macOS Intel、Apple 芯片的安装包。每个包都包含程序、配置示例、中文文档、部署模板和许可文件。校验同一次构建的 `SHA256SUMS` 后解压。版本标签生成公开发行包，开发构建在对应工作流的 Artifacts 中提供，下载开发构建需登录 GitHub。[发行版本](https://github.com/Timskt/StreamBridge/releases) · [开发构建](https://github.com/Timskt/StreamBridge/actions/workflows/ci.yml)

在解压目录打开终端。Windows PowerShell 将 `./streambridge` 换成 `.\streambridge.exe`。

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

4. 在平台上确认设备已注册并发起点播。观察目标会话数、累计写出帧数和队列，再在播放器上确认首个可解码画面、持续动作和音频。工作台保存配置后需重启网关。文件授权、非交互终端编辑码、systemd、Windows 服务与 launchd 操作见[部署与运维](docs/operations.md)。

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

在支持 Bash、tar、zip 和 sha256sum 或 shasum 的主机上运行 `./scripts/package.sh` 可构建六个包及校验清单。单独打包可执行 `./scripts/package.sh linux-armv7`，默认写到 `dist/packages/`，清单只覆盖该次生成的文件。GitHub Actions 在 push 和 PR 时测试及打包，推送 `v*` 版本标签且测试与校验全部通过时创建或更新对应 Release。

嵌入式 Ubuntu 可按 CPU 架构选择 Linux 二进制。FreeRTOS 需要另外适配运行时、网络栈、定时器及内存模型，目前发布目标为具备操作系统和套接字支持的主机。

## 许可

项目采用 MIT 许可证。依赖版本及许可类型列于第三方通知。[项目许可](LICENSE) · [第三方通知](THIRD_PARTY_NOTICES.md)
