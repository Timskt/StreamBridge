# 流桥 StreamBridge

一个 Go 单进程网关：从 RTSP 拉取音视频流，经 MPEG-PS/RTP 上送到一个或多个 GB28181 平台。一个 source 仅拉流一次；为每个目标独立维护 SIP 注册和媒体会话。

已在一套真实摄像机和平台上验证单路 H.264 与 G.711 A-law 输入、同平台两个独立设备注册和同时 TCP 点播。其他设备组合及 ONVIF 控制的验证范围见[兼容性矩阵](docs/protocol-matrix.md)。

## 支持范围（首版目标）

- SIP/UDP 注册、Digest 鉴权、续期、Keepalive、Catalog 和平台发起的 INVITE / ACK / BYE，支持取消待处理的 INVITE。收到 2xx 后，平台需在 5 秒内以 INVITE 的 CSeq 发送 ACK。
- RTSP H.264/H.265 视频与 G.711 A-law/μ-law 音频输入。GB28181 输出支持 PS/RTP over UDP 和网关主动建立的 TCP 连接。
- 一个 RTSP source 对应多个独立 GB28181 目标；每个 source 只拉流一次、只做一次 PS 封装，再扇出到目标。
- 断线退避重连、有界输出队列、关键帧恢复。
- Linux、Windows、macOS 单二进制；无需强制安装 FFmpeg 或数据库。

当前实现不做视频转码。首版音频封装支持 G.711 A-law/μ-law；编解码和平台 SDP/鉴权差异仍需通过目标设备实测。源首次连接、重连或丢包后会等待关键帧。已就绪的源上，`stream_mode: auto` 让新会话从下一关键帧开始，`stream_mode: main` 允许立即发送后续帧。输出队列溢出后两种模式均从关键帧恢复。

## 构建

需要 Go 1.26 或更新版本（gortsplib v5 的最低版本要求）。

```sh
go test ./...
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o bin/streambridge ./cmd/gateway
```

跨平台示例：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/streambridge-linux-amd64 ./cmd/gateway
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/streambridge-linux-arm64 ./cmd/gateway
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o dist/streambridge-linux-armv7 ./cmd/gateway
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dist/streambridge-windows-amd64.exe ./cmd/gateway
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o dist/streambridge-darwin-arm64 ./cmd/gateway
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -o dist/streambridge-darwin-amd64 ./cmd/gateway
```

嵌入式 Ubuntu 根据系统架构选用 amd64、arm64 或 ARMv7 二进制。FreeRTOS 需要另行移植网络栈、定时器和运行时。实测资源占用和测试条件见[运维说明](docs/operations.md)。

## 配置与启动

将 `configs/gateway.example.yaml` 复制为 `configs/gateway.local.yaml`，按实际情况填写平台地址、各项 ID、可通告 IP 和端口范围。示例包含两路输入和两个平台。用本地环境变量分别提供两路完整的来源地址 `CAMERA_RTSP_URL`、`CAMERA2_RTSP_URL`，以及每个平台的 Digest 账号和密码 `GB28181_USERNAME`、`GB28181_PASSWORD`、`GB28181_B_USERNAME`、`GB28181_B_PASSWORD`。启用 ONVIF 时额外设置 `CAMERA_ONVIF_USERNAME` 和 `CAMERA_ONVIF_PASSWORD`。

`validate` 只校验本地配置。`run` 会连接配置的来源和平台。

```sh
./bin/streambridge validate --config configs/gateway.local.yaml
./bin/streambridge run --config configs/gateway.local.yaml
```

`registration_id` 默认取 `device_id`，用在 SIP From、To 和 Contact 的本地身份中。`username` 只用于 Digest 认证。同一注册服务器上，每个目标的注册、设备、通道标识应与其他目标区分，单个目标内可以相同。平台使用独立认证账号时，可为每个目标设置独立的环境变量。

`sources` 可重复配置多个 RTSP 输入；每个 source 下的 `targets` 可重复配置多个 GB28181 目标。每个 source 一条 RTSP 拉流、一个 PS muxer，多目标仅增加各自独立的 RTP 发送器。输入可用 `rtsp_transport: auto|tcp|udp` 选择传输方式。

## 网络

- SIP UDP 监听地址由 `sip.listen_address` 配置。平台必须能访问该地址及端口。
- `sip.advertised_ip` 是注册 Contact 和 SDP 使用的 IPv4 地址。通配监听时必须设置。若 INVITE 的请求地址和端口与该平台在注册成功响应的 Via 中给出的 `received` 和 `rport` 一致，网关会在点播应答的 Contact 中使用这个映射，供平台回送 ACK 和 BYE。
- 用 `sip.rtp_listen_ip` 选择媒体出口网卡。UDP 从 `sip.rtp_port_min` 到 `sip.rtp_port_max` 的端口范围分配发送端口。
- 当平台提供 `TCP/RTP/AVP` 和 `a=setup:passive` 或 `actpass` 时，网关应答 `active`，收到 ACK 后从系统临时端口连接平台。防火墙需允许连接 SDP 中的媒体端口。
- 启用 ONVIF PTZ 时，允许网关向摄像机的 ONVIF HTTP(S) 端口发起连接（常见为 TCP 80/443）。
- RTP 端口映射与 SIP 注册可达性是两件事；平台注册成功不代表媒体端口可达。

平台发来的请求需来自 `server` 对应的 IP，From 用户应为 `server_id`。SDP 媒体目的地址默认限于该平台的服务器 IP。信令和媒体分机部署时，可在对应 target 下用 `media_ips: ["198.51.100.25"]` 增加媒体接收端的 IPv4 地址。此列表只授权媒体发送。部署和排障见[运维说明](docs/operations.md)。

## 安全

- `url`、`username`、`password` 字段支持 `${ENV_VAR}` 环境变量展开；只展开配置中的 `${NAME}`，不二次解释秘密值里的 `$`；缺失变量会由配置校验拒绝。
- 不在日志、错误消息或版本控制中记录 RTSP/ONVIF 密码、完整带凭据 URL、SIP Authorization 或 ONVIF SOAP 内容。
- 本地真实配置文件应限制权限（Linux/macOS 建议 `chmod 600`），并确认不在仓库中。

## GB28181 云台控制（可选）

在 source 下配置 `onvif` 后，该 source 关联的 GB 目标可通过 SIP MESSAGE / MANSCDP `DeviceControl` 下发标准 PTZCmd，StreamBridge 将水平/垂直/变焦/停止转换为 ONVIF PTZ 操作，并在 Catalog 中报告 PTZ 能力。支持速度限制、请求超时和移动看门狗；PTZ 凭据与 RTSP 凭据独立配置。

首期不执行预置位、录像、布防、报警、聚焦、光圈等其他 DeviceControl 命令，收到时向平台回报明确错误。ONVIF 控制不自动降级到海康 ISAPI。真实设备需启用 ONVIF 用户权限并具有可移动的 PTZ profile；方向与速度以摄像机实际 PTZ range 为准。

## 许可证

项目采用 MIT License；依赖清单见 [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md)。
