# 协议与兼容性矩阵

每个直连源共享一次 RTSP 拉流。GB28181 按目标独立注册和点播，通过 RTP 发送 MPEG-PS。RTSP 可单独输出，也可与 GB 并用。原画保留视频编码和可选 G.711，标准版还可为不同输出指定同一个 H.264 滤镜模板。纯 RTSP 模式无需 SIP 监听。

## RTSP 输入与媒体分发

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| RTSP 客户端 | 解析 RTSP、RTSPS 地址。`rtsp_transport` 可选 `auto`、`tcp`（交错传输）或 `udp` | 每个源同时最多建立一个 RTSP 客户端。自动模式下，UDP 收不到媒体时可切换到 TCP。 |
| 拉流时机 | 默认常驻拉流，可启用 `on_demand` | 按需模式在首个活动会话出现时拉流。最后一个活动会话结束后，空闲达到 `idle_timeout_seconds` 才断开。 |
| 关键帧请求 | `keyframe_request` 支持 `off`、`auto`、`pli`、`fir` | 默认关闭。自动模式依赖 SDP 反馈声明。RTCP 请求每连接每秒最多一次，实际响应取决于相机。 |
| 主备切换 | `backup_url` 配置备用 RTSP 或 RTSPS 输入 | 断开后首次立即换路，连续失败时交替退避。稳定的备路可持续工作到下次断开。状态 `using_backup` 标明当前选择。 |
| 工作台视频预览 | Standard、Lite-Web 复用 PS 队列，通过 WebCodecs 解码 Annex B 视频 | 每次预览占用所选分支一个订阅名额。HEVC 解码依赖浏览器、系统和硬件。预览仅传视频。 |
| 视频 | 从 RTP 解包一路 H.264 或 H.265，同时存在时优先选 H.264 | 从 SDP 和码流缓存 SPS、PPS，H.265 还缓存 VPS。随机访问帧需具备完整参数集。单 AU 上限为 8 MiB。 |
| 音频 | 可选一路 G.711 A-law 或 μ-law | 选择一条可识别的 G.711 音轨。缺少匹配音轨时仅转发视频。 |
| 异常恢复 | 首次连接、重连或视频 RTP 序号中断后，等到随机访问帧才恢复输出 | 单独丢失音频包时视频继续。首帧之后若视频停顿达到 `read_timeout_seconds`，即使音频仍在到达也会重连。 |
| MPEG-PS 分发 | 同一源同一输出版本的 GB 和预览会话共享一次 PS 封装。编码单元分支可直接供 RTSP 或处理任务订阅 | `max_sessions` 按每个扇出器合计 PS 和编码单元订阅。等待 ACK 的 TCP 会话占名额，激活后才接收和缓存媒体。 |
| PS 复用速率 | 源的 `ps_mux_rate_kbps` 范围 0–1,677,721。默认 0 沿用 `program_mux_rate=6106`，单位 50 字节/秒 | 按实际码率和突发量选择声明值。系统头 `rate_bound` 至少为 26234，且覆盖该声明。实际发送速率取决于源和带宽。 |
| 大关键帧 | `queue_size`、`queue_max_kib` 和 `queue_max_ms` 分别限制排队项数、有效字节和应用层队龄 | 单个超预算帧可以单独入队，后续小帧可继续使用正常字节预算。观察 `oversized_frames` 和 `overflows` 的增量。 |
| 开始发送 | 源已就绪时，`stream_mode: auto` 等下一个随机访问帧，`main` 立即转发后续帧 | `main` 模式在下一个随机访问帧前可能花屏。队列溢出或帧过期后，两种模式都等随机访问帧恢复，其他会话独立发送。 |

## GB28181 信令与媒体输出

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| SIP 注册 | 通过已绑定的 UDP 套接字发送 REGISTER 和 MESSAGE 心跳（Keepalive），处理 401/407 Digest 认证和 423 Min-Expires | 每个目标的 REGISTER 在重试、续期和注销时沿用 Call-ID，递增 CSeq。有效期依次取匹配的 Contact 的 `expires`、响应头 `Expires`、请求值。到有效期的 2/3 时续期。 |
| 定时注册 | 每个 GB 目标可选 `schedule`，进入窗口开始注册，退出后关闭该目标的已有会话并对有效租约尝试注销 | `time_zone` 使用 IANA 时区，`days` 按开始日匹配，跨午夜延续至次日，截止分钟排除。约每 15 秒检查一次。窗口外目标状态为 `scheduled`，对应指标 `streambridge_outside_schedule` 为 1。 |
| SIP 路由 | 来源 IP 须匹配 `server`，From 用户名须匹配 `server_id` | Request-URI 和 To 中存在的用户标识均须与同一目标匹配，可用注册、设备或通道 ID。XML 中的 DeviceID 对应设备或通道 ID。多个目标均匹配时用来源端口消除歧义。 |
| SIP 对话 | INVITE、ACK、BYE、CANCEL | 用 Call-ID 和双方的 tag 标识对话。ACK 须在 5 秒内到达并沿用 INVITE 的 CSeq 序号，超时释放会话。BYE 序号须递增。CANCEL 仅匹配尚未完成的 INVITE 事务。未知对话的 BYE 或迟到的 CANCEL 返回 481。 |
| SDP 协商 | 单个 `m=video`，采用 `RTP/AVP` 或 `TCP/RTP/AVP`，网关回答 `sendonly` | 从邀约中选择动态负载类型（96–127）的 `PS/90000`，PT 96 可省略 `rtpmap`。邀约提供有效的 `y=` 时沿用其 SSRC。 |
| RTP 目的地址 | 限于注册服务器的 IPv4 地址或目标 `media_ips` 中列出的 IPv4 地址 | `media_ips` 仅用于授权媒体接收地址。SIP 来源仍按 `server` 校验。 |
| RTP/UDP | 每个会话从配置的本地 RTP 端口范围分配端口 | 网关将 PS 封装的 RTP 包发到 SDP 指定的接收端口。 |
| 主动 RTP/TCP | 按 RFC 4145，平台提供 `passive` 或 `actpass`，网关回答 `active`、`connection:new` 和端口 9 | 网关只负责主动连接。收到匹配的 ACK 后，使用系统分配的本地端口连接平台。按 RFC 4571 在每个 RTP 包前写入两字节大端长度。匹配的 BYE 或对端关闭 TCP 均释放会话。 |

### 信令与播放故障定位

| 现象 | 诊断字段或响应 | 互操作检查 |
|---|---|---|
| 目标收不到邀请 | 全局 `unmatched_invites` 增加对应 404，`oversized_invites` 增加对应 413 | 核实时间窗口、SIP 来源、平台身份、请求中的本地标识和请求大小。 |
| 已匹配但邀请失败 | 目标 `rejected_invites`、`last_rejection`、`last_reject_unix` | `sdp` 或 `media_ip` 对应 400，核对 PS 负载和媒体接收地址。`rtp_unavailable` 对应 503，核对本地端口和订阅上限。 |
| 2xx 之后黑屏 | `accepted_invites`、`pending_acks`、`ack_timeouts`、`confirmed_calls`、`media_errors` | 查看 ACK 的 tag 与 CSeq 是否匹配。主动 TCP 还要核对平台是否正在接收连接。媒体错误包含拨号和写入失败。 |
| 首帧慢或只显示一帧 | `first_frame_wait_seconds`、`first_video_ms`、`video_gap_seconds`、`max_video_gap_ms` | 分别核对首次写出与后续进度，再查接收端参数集、解码顺序、画面变化、音频是否持续和缓冲。 |

诊断 JSON 的 `playbacks` 保留最近 64 次邀请，使用 `started_unix_ms` 定位开始时间。各里程碑相对收到 INVITE 的时间以毫秒计，0 表示发生在第一个毫秒内，缺少该字段表示尚未发生。目标汇总中的 `first_video_ms` 则从 ACK 计时。

- `sdp_ms` 标记解析成功。`answer_ms`、`ack_ms`、`connected_ms` 分别对应发出 200 应答、收到匹配 ACK 和 TCP 媒体连接建立。UDP 媒体可能早于 ACK 发出。拒绝和回收可查 `sip_status`、`reason` 与 `closed_ms`。
- `wait_keyframe_ms` 标记开始等关键帧，`keyframe_ms` 表示发送端取到首个视频随机访问帧。`first_video_ms`、`second_video_ms` 和 `last_video_ms` 标记整帧写完，`video_gap_ms` 表示距最后一帧的时间，`max_video_gap_ms` 记录相邻已完成帧的最大间隔。`recoveries` 统计起播后因中断而跳过依赖帧的恢复次数。
- `queue_peak_frames` 是收发和状态采样时观察到的队列峰值，短时尖峰可能漏采。`tcp_write_ms` 是当前整帧写入已耗时间，`max_tcp_write_ms` 是本次会话峰值。每次写入耗时达到 100 毫秒计入 `tcp_slow_writes`，包括因关闭而中断的写入。写入超过 5 秒可见 `tcp_timeout`。

目标写入计数反映网关到本机套接字这一步。若平台再转成 HTTP-FLV、HLS 或其他格式，需确认平台是否转码、实际交给终端的编解码器、封装和位深。工作台使用 WebCodecs，平台网页可能使用 MSE 或其他解码路径。核验 4K H.265 时应在相同时间段对照输入、网关输出、平台返回的媒体和浏览器渲染帧。[现场诊断步骤](architecture.md#现场定位首帧等待和播放停顿)

## RTSP 输出与视频处理

| 能力 | 当前实现 | 条件与边界 |
|---|---|---|
| RTSP 服务 | `rtsp_outputs[].path` 在共享的 `rtsp_listen` 上提供多路径服务，逐路径 Digest 鉴权，RTP 走交错 TCP | 每条路径要求独立配置访问凭据。首次 DESCRIBE 或 SETUP 最多等待约 12 秒获取含参数集的随机访问帧。长 GOP 和编码器排队可能导致 503。 |
| RTSP 多读者 | 同一路径共享一个上游订阅。首次 PLAY 和暂停后恢复的读者单独等待关键帧，已播放的读者继续收流 | PLAY 的 `RTP-Info` 提供轨道 URL。参数集变化时刷新 SDP 并延续 RTP 序号。编码或音轨格式改变时需重新协商。 |
| RTSP 主动发布 | `publish_url` 指向 RTSP 或 RTSPS 服务，使用 ANNOUNCE 和 RECORD，支持 H.264、H.265 和 G.711 | 同一项只选 `path` 或 `publish_url`。发布端等待可解码关键帧，连接失败或参数集变化后重新建连，退避 1–15 秒。 |
| 视频处理 | Standard 使用 FFmpeg，输入 H.264 或 H.265，输出 H.264、YUV 4:2:0。可选 `libx264`、`h264_nvenc`、`h264_vaapi`、`h264_qsv`、`h264_v4l2m2m`、`h264_videotoolbox`、`h264_rkmpp` | 硬件编码需具备对应驱动、运行库和硬件。G.711 可直通，`mute` 可静音。可选 `placeholder_seconds` 启用静音黑色占位帧，生成黑帧需要 `libx264`。 |
| 定时场景 | `filters[].scenes` 按分钟匹配，所有命中场景的图层依声明顺序追加 | 使用与定时注册相同的时区、星期及跨午夜规则。切换有效图层会等新关键帧。持续遮罩放在永久图层。 |
| 多画面 | Standard 使用 FFmpeg `xstack` 和 `libx264`，将 2–4 个不同直连源合成为无声 H.264。支持 H.264 和 H.265 混合输入 | 输出宽高为 64–1920 的偶数且总像素最多 2,073,600，1–30 fps，64–20,000 kbit/s。只引用直连源。个别输入断流时整组重新同步。 |
| JPEG 截图 | 工作台 `GET /api/snapshot` 按请求订阅下一个视频随机访问帧，交给本机 FFmpeg 生成 JPEG | 同时只处理一张。约 9 秒超时。预览和截图各用一个订阅名额，`source` 使用源 ID 或 `源ID/滤镜ID`。 |

### 检测框与动态叠加

Standard 版 `run --web` 提供 `POST /api/detections`，接收外部推理服务给出的整组检测框。请求使用工作台的 Bearer 编辑码、与工作台一致的 `Origin` 和 `Content-Type: application/json`，正文最多 4096 字节。编辑码同时具备工作台配置权限。示例使用虚构的源和模板标识。

```json
{
  "source": "example-source",
  "filter_id": "example-filter",
  "ttl_seconds": 10,
  "boxes": [{"x": 20, "y": 30, "width": 160, "height": 90}]
}
```

- `boxes` 必填，最多 8 个，空数组清除。每个框以永久图层处理后的左上角为原点，单位为整数像素。`x`、`y` 至少为 0，宽高至少为 2，右边和下边均须在画面内且至多 8192。框为红色 3 像素边线，绘制后再应用场景和最终缩放。永久图层、全部场景图层和检测框总计最多 32 层。
- `ttl_seconds` 默认 10，范围 1–60。相同内容可立即续期。新框、修改、清除和到期触发对应编码器重启，等待新关键帧。每路每秒最多一次变化。热更新替换模板会清除旧框。
- 返回 200 表示已应用请求。400 表示字段、格式或请求大小错误，401/403 表示鉴权或同源检查失败，409 表示运行环境、已有滤镜分支或尺寸信息尚未就绪，422 表示参数范围或图层数不合要求。429 时按 `Retry-After` 等待 1 秒再提交。
- 同时传入 `"snapshot": true` 和至少一个框，可获取带标注的 JPEG。等到真实处理分支关键帧后才截图。检测过期或被替换时返回 409，等待帧超时返回 504，解码失败返回 502。
- 高频文本可经 `POST /api/overlay` 或 MQTT 更新模板引用的 `.txt` 素材，最大 1024 字节 UTF-8。结构化数据可经 `POST /api/overlay/data` 或 MQTT 更新 `.json` 素材。活动滤镜按帧检查，检查间隔至少 250 ms。多个模板引用同一文件时共享更新。

滤镜异常时，该分支停止真实画面输出或按配置显示黑色占位帧。录像和多画面读取各自的源图像。接收方需要遮罩时，应逐项核对实际选择的输出版本，以及预览、截图和录像的访问范围。[隐私边界](architecture.md#隐私边界)

## 可选标准版输出与录像

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| SRT 输出 | MPEG-TS over SRT，支持 H.264/H.265，及可选 8 kHz 单声道 G.711 A-law/μ-law | G.711 使用 MPEG-TS private-data stream type `0x06`、`G711` registration descriptor 和 `private_stream_1` PES，沿用源 90 kHz PTS。此注册载荷是 StreamBridge 私有映射，接收端须显式识别 law/sample-rate/channel identification bytes；不认识此映射的播放器会显示为私有数据或忽略音频。非 8 kHz 单声道或不支持的音频只输出视频。MPEG-TS 只按完整 188 字节边界写入 SRT，并在每个访问单元结束时 flush。批量缓存最多 7 个 TS 包，不等待低帧率下一帧；payloadsize 小于 188 字节时配置被拒绝。首帧需带参数集的随机访问帧，视频断流恢复时等带参数集关键帧；音频在等待期间丢弃。断开后按退避重连。 |
| WHIP/WebRTC 输出 | WHIP SDP offer/answer，使用 WebRTC H.264 或 H.265 RTP track，可选 G.711 PCMA/PCMU 音频 track | 原画 H.264/H.265 均可发布。音频仅接受 8 kHz、单声道 G.711 A-law/μ-law，时间戳从源 90 kHz PTS 换算到 8 kHz。接收端必须在 SDP 中接受源编码，否则会话失败，不做隐式转码。等待完整 ICE 收集，使用到 endpoint 选出的本地路由地址，不配置 STUN/TURN 或 trickle ICE。真实 WHIP 服务仍待外部互操作验证。 |
| 循环录像 | 以关键帧为边界切换 MPEG-PS 文件 | 每路有独立目录、字节、文件数和保留期限上限。文件同步后原子改名为 `.ps`。 |
| 事件录像 | 有界预录缓存和可延长后录时间 | 工作台同源触发，或启用 `mqtt.recording_triggers` 后向对应主题发布 `1`。预录缓存有字节上限。队列过期后等待带参数集的随机访问帧。 |
| 场景导演 | Standard 版按源和滤镜共享状态、配置图层和实时仲裁 | 工作台/API 可触发 set、insert、overlay、fault，可取消或续期。可选 MQTT 命令需要 mqtt.scene_triggers 为 true。视频素材插播、动画时间轴和条件调度当前未实现。 |
| FFmpeg 并发上限 | `filter_max_workers` 为 0–256，滤镜和多画面共享 FIFO 队列 | 0 表示不限。等待名额时不订阅源。正值时合成输出只允许拼接原图，避免下游滤镜和合成任务互相占用名额。 |

## MANSCDP 与摄像机控制

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| XML 编码 | UTF-8，包含纯 ASCII 文本 | 纯 ASCII 查询和控制报文也可声明 GB2312、GBK 或 GB18030。含中文等非 ASCII 字符时须使用 UTF-8。 |
| Catalog | 每个目标返回一个配置的通道 | 源已配置 ONVIF 时 `PTZType` 为 1，其他情况为 0。 |
| DeviceControl | 支持 PTZCmd 水平、垂直、斜向移动、变焦和停止 | SIP 200 确认收到请求，另发 MESSAGE 报告执行结果。预置位、聚焦、光圈等未支持的控制返回错误。 |
| ONVIF PTZ | `ContinuousMove` 和 `Stop`，支持 HTTP Digest 和 WS-Security UsernameToken | 要求设备提供启用 PTZ 的媒体配置及连续运动速度范围，账号具备控制权限。网关仅走 ONVIF，无自动 ISAPI 回退。 |

## 构建平台

打包脚本使用 `CGO_ENABLED=0` 构建 Go 可执行文件，覆盖 Linux amd64、arm64、ARMv7，Windows amd64，以及 macOS amd64、arm64。每个架构提供 Standard、Lite-Web 和 Lite 三个变体。三个版本都支持 GB 定时注册和 RTSP 原画输出。Lite-Web 保留工作台，Lite 进一步移除 Web。ONVIF、MQTT、滤镜、检测框、拼接、SRT、WHIP 与录像需要 Standard。原画转发直接处理编码单元，启用滤镜、合成或工作台 JPEG 截图时需要本机 FFmpeg。[部署与运维](operations.md) · [流畅度和资源实测](architecture.md)

## 验证范围

### 旧版本的授权现场实测

以下两次记录仅覆盖当时的设备、平台和软件版本。

- **单路播放**。网关通过 RTSP/TCP 拉取一路主码流，完成 SIP/UDP Digest 注册、续期和 Keepalive。打开平台的 HTTP-FLV 流触发新的 INVITE，网关收到 ACK 后主动连接独立媒体服务器并通过 TCP 发送媒体。回放解码得到 H.264 视频（1920×1080，25 fps）和单声道 G.711 A-law 音频（8 kHz），观看者确认画面正常。播放结束后平台关闭媒体连接，现场未捕获 SIP BYE。
- **同一源双路并发**。两个设备 ID 在同一台 SIP 服务器上注册。两个并发的 HTTP-FLV 请求触发两路 TCP 输出，共用一条 RTSP 连接。两份样本各长 34 秒，每份解码得到 854 帧视频和 858 帧音频。平台关闭两条 TCP 连接，两次注销请求均获成功响应。

### 本地自动化测试与现场待验证项

仓库中的自动化测试使用本地 RTSP、SIP、ONVIF 和 RTP 端点，覆盖 BYE 释放对话、CANCEL 事务匹配、ACK 超时清理、Catalog、PTZ 指令转换、不同编码的 PS 封装、UDP 和主动 TCP 收发、热更新时其他对话持续收流、停帧诊断和预览分帧。弱网测试覆盖 UDP 乱序、重复和突发丢包、视频停顿重连、PLI/FIR、TCP 写阻塞与超时、慢端恢复、共享缓冲回收和循环点播。详见[本机实测与复测方法](architecture.md#缓冲复用与弱网实测)。升级与回滚使用模拟 Release、临时程序和归档文件验证。Windows CI 在原生运行器上用两个版本号构建程序，连续执行两次回退并检查版本。

本机模拟验证了时区与跨午夜窗口、定时注册后点播和退出回收、重新进入时的注册序列，以及滤镜场景切换和检测框到期。合成测试使用 H.264 与 H.265 两路本机图样，解码 320×96 拼接视频并检查两侧布局、连续画面变化、时间戳和中断后关键帧恢复。检测框测试在同一订阅上解码 160×96 H.264 的三个阶段，检查红框出现和消失时永久黑色遮罩持续生效。

现场仍需按实际通道核验 4K H.265、G.711 μ-law、平台转码及浏览器播放、UDP 媒体路由和 Catalog 处理。外部 RTSP 持续发布、真实 WHIP 服务、硬件编码和实体云台的验证取决于目标环境及相应授权。
