# StreamBridge 部署与运维

## 选择安装包

按目标系统和 CPU 架构选择发行包。Linux 和 macOS 可用 `uname -m` 查看架构。网关为关闭 CGO 的 Go 单一可执行文件，内置本地工作台，运行时无需安装 Go、FFmpeg 或数据库。

| 系统 | 架构 | 包名 |
|---|---|---|
| Linux | `x86_64` | `streambridge-linux-amd64.tar.gz` |
| Linux | `aarch64` | `streambridge-linux-arm64.tar.gz` |
| Linux | `armv7l` | `streambridge-linux-armv7.tar.gz` |
| Windows | x64 | `streambridge-windows-amd64.zip` |
| macOS | Intel | `streambridge-darwin-amd64.tar.gz` |
| macOS | Apple 芯片 | `streambridge-darwin-arm64.tar.gz` |

解压前，计算下载文件的 SHA-256 并与同一版本 `SHA256SUMS` 中对应文件的值比对。Linux 可用 `sha256sum`，macOS 可用 `shasum -a 256`，Windows PowerShell 可用 `Get-FileHash -Algorithm SHA256`。从源码打包时在项目根目录执行 `./scripts/package.sh`，默认输出到 `dist/packages/`。追加单个目标名（如 `linux-armv7`）可只打该架构的包。

以下命令从解压目录运行。若从源码构建到 `bin/`，将 `./streambridge` 换成 `./bin/streambridge`。Windows 使用 `.\streambridge.exe`。

## 配置与首次启动

1. 把 `configs/gateway.example.yaml` 复制为 `configs/gateway.local.yaml`。Linux 和 macOS 执行 `chmod 600 configs/gateway.local.yaml`，Windows 用文件权限限制访问。示例有两路输入，每路配置两个平台目标。删除多余的输入和目标，替换示例地址、域和标识。
2. 每路输入用唯一的 `sources[].id`。同一路流要发往多个平台时，在该输入的 `targets` 中添加目标，所有目标共享一次 RTSP 拉流和一次 PS 封装。每个目标独立注册，每个点播会话独立发送媒体。
3. 同一注册服务器（主机和端口）上，不同目标的 `registration_id`、`device_id` 和 `channel_id` 不能交叉重复。同一个目标内三者可以相同。`registration_id` 默认为 `device_id`，用于 SIP 注册地址和 Contact。`username` 用于 Digest 认证，平台允许时可共用账号。
4. 设置网关进程的环境变量。网关读取配置时将 `${NAME}` 展开一次，保留变量值中的字面量 `$`。缺少所引用的变量会导致加载失败。服务进程和交互终端需要分别确认环境变量可用。

| 示例变量 | 用途 |
|---|---|
| `CAMERA_RTSP_URL`、`CAMERA2_RTSP_URL` | 两个源的完整 RTSP 或 RTSPS 地址，填入各自的 `url` 引用 |
| `GB28181_USERNAME`、`GB28181_PASSWORD` | 平台 A 的 Digest 账号和密码 |
| `GB28181_B_USERNAME`、`GB28181_B_PASSWORD` | 平台 B 的 Digest 账号和密码。若按设备分配凭据，为各目标改用独立的变量名 |
| `CAMERA_ONVIF_USERNAME`、`CAMERA_ONVIF_PASSWORD` | 启用云台时使用独立且具有 PTZ 权限的 ONVIF 账号 |

先在实际运行环境中检查版本和配置。`validate` 解析环境变量并校验本地配置，连通性和平台授权在 `run` 时确认。前台运行时按 Ctrl+C 正常退出。

```sh
./streambridge version
./streambridge validate --config configs/gateway.local.yaml
./streambridge run --config configs/gateway.local.yaml
```

## 本地工作台

只需编辑配置时，启动独立编辑器。此模式可在设置服务环境变量前校验模板结构，不连接摄像机和平台，也不提供实时状态。

```sh
./streambridge edit --config configs/gateway.local.yaml
```

如需观察点播、注册和丢包情况，退出独立编辑器，在启动网关时加上 `--web`。

```sh
./streambridge run --config configs/gateway.local.yaml --web
```

- 在网关所在主机打开终端显示的地址，默认为 `127.0.0.1:8080`。工作台仅监听本机回环地址。端口冲突时用 `--web-port` 指定其他端口，或用 `--web-port 0` 自动分配。输入终端显示的临时编辑码，刷新页面或锁定后需重新输入。
- 在「网络与日志」中填写 SIP 和 RTP 参数，在「摄像机」下编辑「输入与重连」「GB28181 目标」和「ONVIF」。已保存的敏感项留空保留原值，输入新值可替换。「导出脱敏模板」会将直接填写的拉流地址、账号和密码替换为环境变量引用。导出文件仍包含平台地址和标识。
- 先点「校验」，再点「保存配置」。如果文件被其他进程修改，重新加载磁盘版本后再编辑。保存后用服务的环境变量运行 `validate`，**重启网关后新配置生效**。重启前「运行状态」反映当前进程已加载的配置。
- 编辑码在进程启动时生成。重定向标准输出时，增加 `--web-code-file /受限目录/session.web-code`，指定一个尚不存在的文件。该文件在 Unix 上以 `0600` 创建，正常退出时清理。Windows 需事先限制目录的 ACL。服务模板默认关闭工作台，Windows 的 `run --web` 用于前台控制台。远程运维可通过 SSH 将本地 `127.0.0.1:8080` 转发到网关的 `127.0.0.1:8080`，访问时使用同一 IP 和端口。
- 文件不存在时可新建，父目录需已存在。编辑器要求单份 YAML、已知字段、普通文件且大小不超过 2 MiB。保存会按结构重新生成 YAML，原始注释、锚点和排版会丢失。完整环境变量引用会保留，混合了固定内容和变量的拉流地址以隐藏值处理，导出时整项改为新变量。直接填入的秘密会写进本机配置文件。仅有读取权限时可以导出脱敏模板。

## 网络与端口

| 通路 | 配置与方向 |
|---|---|
| RTSP 输入 | 放行网关到摄像机的 RTSP 控制连接。`rtsp_transport` 可选 `auto`、`tcp` 或 `udp`。UDP 还需允许摄像机向协商的端口回传媒体，受限网络可选 TCP 交错传输。 |
| SIP/UDP | `sip.listen_address` 默认 `0.0.0.0:5060`。允许平台与该端口双向通信。网关使用同一绑定套接字发送 REGISTER 和 Keepalive。`sip.advertised_ip` 填平台可达的单播 IPv4 地址，通配监听时必须显式填写。 |
| RTP/UDP 输出 | `sip.rtp_listen_ip` 选择本地媒体网卡。每个 UDP 会话从 `sip.rtp_port_min` 至 `sip.rtp_port_max` 分配一个可用本地端口（默认 30000 到 30100，含两端），向 SDP 指定的接收端发送。 |
| 主动 RTP/TCP 输出 | 平台监听 SDP 给出的端口，提供 `a=setup:passive` 或 `actpass`。网关应答 `active`、`a=connection:new` 和端口 9，收到匹配的 ACK 后，从 `sip.rtp_listen_ip` 和系统分配的临时端口主动连接平台。防火墙应允许这一出站连接。 |
| ONVIF 控制 | 启用后，允许网关连接摄像机设备服务使用的 HTTP(S) 端口。 |

平台的 SIP 请求须来自目标 `server` 对应的 IP，From 用户应匹配 `server_id`。媒体接收端默认使用该服务器的 IPv4 地址。信令与媒体分机部署时，在目标 `media_ips` 中逐个列出额外的单播 IPv4 地址。此列表仅授权 RTP 目的地址，SIP 来源仍按 `server` 校验。

若 INVITE 的 Request-URI 使用了该平台在成功注册响应的 Via 中报告的 `received` 和 `rport`，网关会把这组 NAT 映射写入会话 Contact，供平台回送 ACK 和 BYE。匹配的 BYE 或 TCP 接收端断开会释放对应输出。正常停机时，每个有效注册都会限时尝试发送 `Expires: 0` 的 REGISTER。注销失败会记录日志，平台保留的绑定按已授予的期限到期。

## 低配设备调优

先根据摄像机码率和同时点播数估算带宽。每路源只拉一次，**每个会话都要发送一份完整的编码流**。例如，约 6 Mbit/s 的源同时点播两次，合计上行约 12 Mbit/s，另需预留封装、传输开销和关键帧突发带宽。若持续超出链路容量，可降低摄像机码率，改用子码流地址，或限制并发数。

下表字段按 `sources[]` 中的每一路源配置，`reconnect` 下的两个字段用于控制重连。旧配置省略这些字段时应用默认值。

| 字段 | 默认值 | 调整方法 |
|---|---|---|
| `on_demand` | `false` | 默认启动即拉流。低频点播可改为 `true`，有媒体订阅时再连接摄像机，空闲时仍维持 SIP 注册与心跳。首次点播需等待建连和关键帧。 |
| `idle_timeout_seconds` | `10` | 按需模式下，最后一个活动订阅结束后延迟停流的秒数。间隔内再次点播可复用拉流连接。 |
| `read_timeout_seconds` | `10` | RTSP 读取超时秒数。首个有效视频帧之后，即使音频持续到达，视频停帧达到此时长也会触发重连。 |
| `reconnect.min_seconds`、`reconnect.max_seconds` | `2`、`30` | 断线后的退避基准从最小值逐次翻倍到最大值，实际等待带有少量随机浮动。 |
| `max_sessions` | `0` | 每路源跨所有目标的并发会话上限。`0` 表示不限。按可用上行带宽和设备负载设置。等待 ACK 的会话也占名额。 |
| `queue_size` | `64` | 每个会话缓冲的 PS 帧数，包含音频和视频。允许 1 到 1024，填 0 使用默认值。 |
| `queue_max_kib` | `0` | 每个会话排队的 PS 有效载荷预算，单位 KiB。`0` 关闭此项限制。 |
| `queue_max_ms` | `0` | PS 帧允许在队列中停留的毫秒数。`0` 关闭此项限制。 |
| `ps_mux_rate_kbps` | `0` | PS 声明复用速率，单位 kbit/s。默认沿用 gomedia 的 `program_mux_rate=6106` 和 `rate_bound=26234`（每单位 50 B/s）。严格按头部声明处理高码率的接收端，可填写含封装开销的峰值，例如 `64000`。系统头的上限随声明值提高。摄像机决定实际码率。 |

例如，低频点播、最多两个并发会话的设备可从下面的参数开始试调。把这些字段合并到现有源配置中，在目标板上观察首帧耗时、上行带宽、CPU、RSS 和队列溢出增量。

```yaml
on_demand: true
idle_timeout_seconds: 10
max_sessions: 2
queue_size: 32
queue_max_kib: 512
queue_max_ms: 500
```

帧数、字节或帧龄触及限制时，网关会清空该会话的积压，接收当前新帧并标记不连续，从可解码的随机访问帧恢复。其他会话独立发送。即使没有新帧入队，发送端也会跳过已过期的帧。空队列允许放入一个超过字节预算的大帧（常见于关键帧），后续帧仍享有常规字节预算。估算内存时还需计入大帧、在途数据及进程自身开销。

## 作为系统服务运行

### Linux / systemd

1. 创建非特权用户和同名组 `streambridge`，新建 `/etc/streambridge`。安装程序到 `/usr/local/bin/streambridge`，把已校验的配置放到 `/etc/streambridge/gateway.yaml`，确保服务账号可读。
2. 把所需变量按每行一个 `NAME=value` 写入 `/etc/streambridge/secrets.env`，由 root 持有并设为 `0600`。系统服务管理器负责读取这个文件。示例单元在启动前执行 `validate`，并以只读方式访问配置目录。
3. 用管理员权限安装并启动服务。

```sh
sudo install -m 0644 deploy/systemd/streambridge.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now streambridge.service
systemctl status streambridge.service
sudo journalctl -u streambridge.service -n 100
```

如需使用工作台改配置，可用对配置文件和目录均有写权限的本地账号执行 `streambridge edit --config /etc/streambridge/gateway.yaml`。保存通过同目录临时文件替换，Unix 下新文件属于编辑账户，权限为 `0600`。若以 root 编辑而服务账号是 `streambridge`，重启前重新授予服务组读取权限。

```sh
sudo chown root:streambridge /etc/streambridge/gateway.yaml
sudo chmod 0640 /etc/streambridge/gateway.yaml
sudo systemctl restart streambridge.service
```

### Windows 服务

将程序、脚本和配置保存在固定目录。为服务进程提供环境变量，或使用服务账号可读、已限制访问权限的本地配置。修改机器级环境变量后重启系统，让服务管理器读取新值。在解压目录以管理员身份打开 PowerShell。

```powershell
.\deploy\windows\install.ps1 -GatewayPath .\streambridge.exe -ConfigPath .\configs\gateway.local.yaml
Start-Service StreamBridge
Get-Service StreamBridge
```

脚本默认创建自动启动的 `StreamBridge` 服务。程序响应服务控制管理器的启动、停止及关机事件，也可在控制台前台运行。配置更新后使用 `Restart-Service StreamBridge`。

### macOS / launchd

复制 `deploy/macos/com.example.streambridge.plist` 到受保护的位置，替换环境变量占位符。模板使用 `/usr/local/bin/streambridge` 和 `/usr/local/etc/streambridge/gateway.yaml`，日志写入 `/var/log/streambridge.log` 和 `/var/log/streambridge.err`。选择能读取配置并写入日志的服务账号，限制包含凭据的 plist 的读取权限。

以系统级服务为例，在配置好的 plist 中添加 `UserName` 键并指定非特权服务账号。未指定时，系统级 launchd 服务以 root 运行。将模板先安装到 `/Library/LaunchDaemons/`，再以管理员权限编辑文件以替换占位符。文件所有者应为 `root:wheel`，权限为 `0600`。

```sh
sudo install -o root -g wheel -m 0600 deploy/macos/com.example.streambridge.plist /Library/LaunchDaemons/com.example.streambridge.plist
sudoedit /Library/LaunchDaemons/com.example.streambridge.plist
sudo plutil -lint /Library/LaunchDaemons/com.example.streambridge.plist
sudo launchctl bootstrap system /Library/LaunchDaemons/com.example.streambridge.plist
sudo launchctl print system/com.example.streambridge
```

仅更新网关 YAML 后，可用 `sudo launchctl kickstart -k system/com.example.streambridge` 重启。修改 plist 后，先用 `sudo launchctl bootout system/com.example.streambridge` 卸载，再重新执行 `bootstrap`。

## 可选云台控制

确认设备已启用 ONVIF、账号具备 PTZ 权限、现场允许移动，并核对该型号的方向和速度范围后，再在对应源上启用 `onvif`。`endpoint` 指向设备服务，凭据单独配置。`profile_token` 留空时选择首个带 PTZ 配置的 Profile。

- 平台通过 SIP MESSAGE 发送 MANSCDP `DeviceControl`。网关校验 `PTZCmd`，把水平、垂直、斜向移动、变焦和停止转换为 ONVIF `ContinuousMove` 或 `Stop`。
- `speed_scale` 控制速度比例，`request_timeout_seconds` 限制单次请求时间，`move_watchdog_seconds` 到时自动停止。默认值分别为 0.5、5 秒和 2 秒。收到停止指令后取消看门狗并调用 `Stop`。
- SIP 200 表示已收到消息，执行结果见后续 `DeviceControl` 响应 MESSAGE。预置位、录像、报警、布防、聚焦和光圈等命令返回 `UNSUPPORTED_CONTROL`。

## 运行状态与排障

随网关启动工作台后，打开「运行状态」。页面每 5 秒刷新，也可点「立即刷新」。按源查看最近一帧、当前会话、累计重试、累计丢包、队列溢出和超预算大帧提示。按目标查看注册租约、已确认会话数、排队帧数、累计写出视频帧数和最近写出时间。累计指标以进程运行为周期。多个会话的写出数合计到该目标。

### 黑屏或只出一帧

1. 记录从点播到 ACK、从 ACK 到第一幅可解码画面分别用了多久，使用带秒钟或持续动作的画面。若只有开头黑屏，先对照 GOP 时长。例如 25 fps 且每 50 帧一个关键帧，中途点播可能等近 2 秒。低延迟场景可在摄像机端缩短 GOP，同时关注关键帧增加带来的带宽开销。
2. 首帧后若停住，记录持续时间、声音是否继续以及断开重开前后的会话数。每隔几秒查看源的「最近一帧」和各目标写出计数。源帧龄持续增长时查输入和重连；源在更新、单个目标队列变长时查带宽、ACK 和接收端读取；源和写出计数都在增长时，在平台收流处核对 RTP 序号、视频时间戳、解码帧和画面内容。
3. 核对另一个目标同时播放的情况。区分有无关键帧、收到后能否解码、后续帧时间戳和实际内容能否持续变化。统计多次点播的失败次数和最长中断。HTTP 成功、首包及本机写出计数分别只能说明对应环节。模拟测试数据见[架构与性能](architecture.md)。

### 常见状态

| 现象 | 检查顺序 |
|---|---|
| 已注册，摄像机显示「按需待机」 | 检查 `on_demand`。按需模式下空闲待机属正常现象。TCP 点播要等匹配的 ACK 才会激活订阅。 |
| 反复「重连中」或最近一帧持续变旧 | 查脱敏的 RTSP 错误、路径和账号权限。检查摄像机视频是否停发。若丢包持续增长或网络限制 UDP，可试用 `rtsp_transport: tcp`。累计丢包包含音频和视频，单独丢音频包不会中断视频。 |
| 「等待关键帧」时间过长 | 检查摄像机 GOP 间隔。首次连接、重连或视频序列中断后，网关等待随机访问帧。源就绪后，新会话默认 `stream_mode: auto` 等下一关键帧，`main` 立即发送后续帧，首个关键帧前可能花屏。两种模式在队列溢出后都需等关键帧恢复。 |
| 「注册中」持续过久或「注册重试中」 | 检查 SIP 监听端口、双向 UDP、`server`、`domain`、注册标识及 Digest 凭据。关注注册剩余时间，结合日志区分注册、续期和心跳失败。 |
| 平台请求被拒绝 | 核对 SIP 来源 IP 和 From。Request-URI、To，以及 DeviceControl XML 中的 DeviceID 均应指向同一目标。其他字段能唯一定位目标时，允许来源端口变化。若返回 `400 Bad SDP`，检查 PS/90000 负载类型和媒体目的地址是否在授权范围内。 |
| 已注册但点播中断 | 核对 INVITE 应答 Contact、NAT 映射、Call-ID 和双方标签。平台需在 5 秒内用相同 INVITE 序号回送 ACK。UDP 检查本地 RTP 端口范围，TCP 检查主动连接角色、出口网卡和接收端防火墙。TCP 连接和每帧写入各有 5 秒超时。 |
| `503 RTP Unavailable` | 检查 UDP 端口是否耗尽、媒体网卡能否绑定以及 `max_sessions` 是否已满。状态页按已收到 ACK 的会话计数，等待 ACK 的会话可能已占用名额。 |
| 仅个别目标卡顿，溢出持续增加 | 核对上行带宽和平台接收速度。短时突发可适当增加队列预算，持续拥塞时降低摄像机码率或减少并发。 |
| `CAMERA_CONTROL_FAILED` | 检查设备返回的服务地址和配置端点的协议、主机、端口是否一致，确认 Profile 含 PTZ 配置、设备声明连续速度范围，且账号具备 HTTP Digest 和 WS-Security 所需权限。检查设备和网络日志时避免记录 SOAP 正文。 |

## 历史容量实测

以下为**旧版本**的历史数据。该历史部署尚未升级到当前版本。实测使用 Ubuntu 22.04、Intel Core i7-10700K、amd64、关闭 CGO。单个 StreamBridge 进程通过 RTSP/TCP 拉取一路 H.264 1920×1080、25 fps 视频和 G.711 A-law 音频，同一 SIP 注册服务器上的两个设备标识分别接收独立的主动 TCP 媒体会话。

CPU 使用率以单个逻辑 CPU 为 100%，带宽来自 Linux TCP 套接字计数器。播放和解码运行在其他进程中。

| 活动输出数 | 样本数（每秒 1 次） | 平均 CPU | 平均 RSS | 采样峰值 RSS | 输入 | 合计输出 |
|---|---:|---:|---:|---:|---:|---:|
| 0 | 19 | 1.05% | 15.08 MiB | 15.57 MiB | 5.95 Mbit/s | 0 |
| 2 | 50 | 1.65% | 15.08 MiB | 15.52 MiB | 6.11 Mbit/s | 12.22 Mbit/s |

实际容量受编码、码率、队列占用、网络和处理器影响。评估新部署时，使用目标板、实际摄像机参数和预期并发点播数测量。历史点播与协议验证范围见[协议与兼容性矩阵](protocol-matrix.md)。
