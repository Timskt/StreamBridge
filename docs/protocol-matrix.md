# 协议与兼容性矩阵

StreamBridge 保留摄像机的原始音视频编码，解包后重新封装为 MPEG-PS，通过 RTP 发往 GB28181 平台。每个视频源可关联多个平台目标，目标分别注册，各自建立媒体会话。

## RTSP 输入与媒体分发

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| RTSP 客户端 | 解析 RTSP、RTSPS 地址。`rtsp_transport` 可选 `auto`、`tcp`（交错传输）或 `udp` | 每个源同时最多建立一个 RTSP 客户端。自动模式下，UDP 收不到媒体时可切换到 TCP。 |
| 拉流时机 | 默认常驻拉流，可启用 `on_demand` | 按需模式在首个活动会话出现时拉流。最后一个活动会话结束后，空闲达到 `idle_timeout_seconds` 才断开。 |
| 关键帧请求 | `keyframe_request` 支持 `off`、`auto`、`pli`、`fir` | 默认关闭。自动模式依赖 SDP 反馈声明。RTCP 请求每连接每秒最多一次，实际响应取决于相机。 |
| 标准版 Web 预览 | 复用 PS 队列，提取视频并交给浏览器 WebCodecs 解码 | 占用本源一个会话名额。H.265 需浏览器及系统支持，预览只提供视频。 |
| 视频 | 从 RTP 解包一路 H.264 或 H.265，同时存在时优先选 H.264 | 从 SDP 和码流缓存 SPS、PPS，H.265 还缓存 VPS。随机访问帧需具备完整参数集。单 AU 上限为 8 MiB。 |
| 音频 | 可选一路 G.711 A-law 或 μ-law | 选择一条可识别的 G.711 音轨。缺少匹配音轨时仅转发视频。 |
| 异常恢复 | 首次连接、重连或视频 RTP 序号中断后，等到随机访问帧才恢复输出 | 单独丢失音频包时视频继续。首帧之后若视频停顿达到 `read_timeout_seconds`，即使音频仍在到达也会重连。 |
| MPEG-PS 分发 | 同一源的会话共享一次 PS 封装，音视频共用一条跨重连的时间线 | 每个会话独立维护发送队列、套接字、RTP 序号和 SSRC。`max_sessions` 按源限制并发，等待 ACK 的 TCP 会话也占用名额。 |
| 开始发送 | 源已就绪时，`stream_mode: auto` 等下一个随机访问帧，`main` 立即转发后续帧 | `main` 模式在下一个随机访问帧前可能花屏。队列溢出或帧过期后，两种模式都等随机访问帧恢复，其他会话独立发送。 |

## GB28181 信令与媒体输出

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| SIP 注册 | 通过已绑定的 UDP 套接字发送 REGISTER 和 MESSAGE 心跳（Keepalive），处理 401/407 Digest 认证和 423 Min-Expires | 每个目标的 REGISTER 在重试、续期和注销时沿用 Call-ID，递增 CSeq。有效期依次取匹配的 Contact 的 `expires`、响应头 `Expires`、请求值。到有效期的 2/3 时续期。 |
| SIP 路由 | 来源 IP 须匹配 `server`，From 用户名须匹配 `server_id` | Request-URI 和 To 中存在的用户标识均须与同一目标匹配，可用注册、设备或通道 ID。XML 中的 DeviceID 对应设备或通道 ID。多个目标均匹配时用来源端口消除歧义。 |
| SIP 对话 | INVITE、ACK、BYE、CANCEL | 用 Call-ID 和双方的 tag 标识对话。ACK 须在 5 秒内到达并沿用 INVITE 的 CSeq 序号，超时释放会话。BYE 序号须递增。CANCEL 仅匹配尚未完成的 INVITE 事务。未知对话的 BYE 或迟到的 CANCEL 返回 481。 |
| SDP 协商 | 单个 `m=video`，采用 `RTP/AVP` 或 `TCP/RTP/AVP`，网关回答 `sendonly` | 从邀约中选择动态负载类型（96–127）的 `PS/90000`，PT 96 可省略 `rtpmap`。邀约提供有效的 `y=` 时沿用其 SSRC。 |
| RTP 目的地址 | 限于注册服务器的 IPv4 地址或目标 `media_ips` 中列出的 IPv4 地址 | `media_ips` 仅用于授权媒体接收地址。SIP 来源仍按 `server` 校验。 |
| RTP/UDP | 每个会话从配置的本地 RTP 端口范围分配端口 | 网关将 PS 封装的 RTP 包发到 SDP 指定的接收端口。 |
| 主动 RTP/TCP | 按 RFC 4145，平台提供 `passive` 或 `actpass`，网关回答 `active`、`connection:new` 和端口 9 | 网关只负责主动连接。收到匹配的 ACK 后，使用系统分配的本地端口连接平台。按 RFC 4571 在每个 RTP 包前写入两字节大端长度。匹配的 BYE 或对端关闭 TCP 均释放会话。 |

## 可选标准版输出与录像

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| SRT 输出 | MPEG-TS over SRT，支持 H.264/H.265 | 只发布视频，G.711 不映射到 SRT MPEG-TS 轨道。首帧需带参数集的随机访问帧，断开后按退避重连。 |
| WHIP/WebRTC 输出 | WHIP SDP offer/answer，使用 WebRTC H.264 RTP track | 仅支持 H.264 视频，不支持 H.265/G.711。等待完整 ICE 收集，使用到 endpoint 选出的本地路由地址，不配置 STUN/TURN 或 trickle ICE。真实 WHIP 服务尚未互操作验证。 |
| 循环录像 | 以关键帧为边界切换 MPEG-PS 文件 | 每路有独立目录、字节、文件数和保留期限上限。文件同步后原子改名为 `.ps`。 |
| 事件录像 | 有界预录缓存和可延长后录时间 | 工作台同源触发。预录缓存有字节上限。队列过期后等待带参数集的随机访问帧。 |
| FFmpeg 并发上限 | `filter_max_workers` 为 0–256 | 0 表示不限。Standard 版按模板 FIFO 排队，等待名额时不订阅源，最后输出结束或编码错误后释放。 |

## MANSCDP 与摄像机控制

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| XML 编码 | UTF-8，包含纯 ASCII 文本 | 纯 ASCII 查询和控制报文也可声明 GB2312、GBK 或 GB18030。含中文等非 ASCII 字符时须使用 UTF-8。 |
| Catalog | 每个目标返回一个配置的通道 | 源已配置 ONVIF 时 `PTZType` 为 1，其他情况为 0。 |
| DeviceControl | 支持 PTZCmd 水平、垂直、斜向移动、变焦和停止 | SIP 200 确认收到请求，另发 MESSAGE 报告执行结果。预置位、聚焦、光圈等未支持的控制返回错误。 |
| ONVIF PTZ | `ContinuousMove` 和 `Stop`，支持 HTTP Digest 和 WS-Security UsernameToken | 要求设备提供启用 PTZ 的媒体配置及连续运动速度范围，账号具备控制权限。网关仅走 ONVIF，无自动 ISAPI 回退。 |

## 构建平台

打包脚本使用 `CGO_ENABLED=0` 构建 Go 可执行文件，覆盖 Linux amd64、arm64、ARMv7，Windows amd64，以及 macOS amd64、arm64。每个架构提供 Standard、Lite-Web 和 Lite 三个变体。Lite-Web 移除 ONVIF、MQTT、FFmpeg 滤镜、SRT、WHIP 与录像。Lite 还移除 Web 编辑器。运行时无需 FFmpeg，原画直通不启动编码器。[部署与运维](operations.md) · [流畅度和资源实测](architecture.md)

## 验证范围

### 旧版本的授权现场实测

以下两次记录仅覆盖当时的设备、平台和软件版本。

- **单路播放**。网关通过 RTSP/TCP 拉取一路主码流，完成 SIP/UDP Digest 注册、续期和 Keepalive。打开平台的 HTTP-FLV 流触发新的 INVITE，网关收到 ACK 后主动连接独立媒体服务器并通过 TCP 发送媒体。回放解码得到 H.264 视频（1920×1080，25 fps）和单声道 G.711 A-law 音频（8 kHz），观看者确认画面正常。播放结束后平台关闭媒体连接，现场未捕获 SIP BYE。
- **同一源双路并发**。两个设备 ID 在同一台 SIP 服务器上注册。两个并发的 HTTP-FLV 请求触发两路 TCP 输出，共用一条 RTSP 连接。两份样本各长 34 秒，每份解码得到 854 帧视频和 858 帧音频。平台关闭两条 TCP 连接，两次注销请求均获成功响应。

### 本地自动化测试与现场待验证项

仓库中的自动化测试使用本地 RTSP、SIP、ONVIF 和 RTP 端点，覆盖 BYE 释放对话、CANCEL 事务匹配、ACK 超时清理、Catalog、PTZ 指令转换、不同编码的 PS 封装、UDP 和主动 TCP 收发、热更新时其他对话持续收流、停帧诊断和预览分帧。弱网测试覆盖 UDP 乱序、重复和突发丢包、视频停顿重连、PLI/FIR、TCP 写阻塞与超时、慢端恢复、共享缓冲回收和循环点播。详见[本机实测与复测方法](architecture.md#缓冲复用与弱网实测)。升级与回滚使用模拟 Release、临时程序和归档文件验证。Windows CI 在原生运行器上用两个版本号构建程序，连续执行两次回退并检查版本。

仍需在目标设备和平台上核验 H.265 与 G.711 μ-law 播放、UDP 媒体路由、平台对 Catalog 响应的处理，以及使用独立授权的 ONVIF 账号操控实体云台。
## RTSP 输出与视频处理

| 能力 | 当前实现 | 本机验证 |
|---|---|---|
| RTSP 拉流路径 | TCP RTSP 服务、Digest 认证、多路径、独立读者关键帧起播 | 本地 gortsplib fake server，H.264 单元接收和错误密码拒绝 |
| RTSP 主动发布 | RTSP/RTSPS URL、ANNOUNCE/RECORD、G.711 直通、断线退避 | API 与格式单元测试通过，持续发布长测仍需补充 |
| 滤镜 | 标准版 FFmpeg H.264、参数集恢复、隐私遮罩失败保护、文字图片和几何图层 | H.264/H.265、B 帧、G.711、低帧率和多图层本地 E2E |
| 动态叠加 | 工作台和 MQTT 写入受限 .txt 文件，250 ms 热更新 | 文件权限、大小、UTF-8、配置绑定测试通过 |
| 截图 | 工作台认证的 JPEG 关键帧截图 | 代码路径和鉴权测试通过，真实浏览器截图依赖现场 FFmpeg |
