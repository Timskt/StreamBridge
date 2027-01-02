# 协议与兼容性矩阵

## GB 在播模板换绑

在同一摄像机、两个 GB 直连目标、H.264 无音轨和单编码器的本机回环中，工作台将两路依次换到共享遮罩，再逐一改回原画。原 SIP 对话持续到 BYE，切换沿用 SSRC 和序号。最后一个滤镜读者可把自己的上游 AU 名额转给原画 PS 订阅。其他读者仍需旧分支且没有空位时，按容量不足结束受影响的点播。录音、其他协议和真实平台按各自测试范围验收。[订阅上限 2、3 的逐帧验证](scene-director.md#同一摄像机两路-gb-在播换绑)

## 共享虚拟频道主动发布

Standard 的 `TestVirtualSourcePublishesRTSPSRTAndWHIP` 用同一频道同时对接本机 RTSP 录制端、SRT 监听端和 WHIP 测试接收端。H.264、H.265 分别配 PCMA、PCMU，在 FFmpeg 4.4.2 和 8.0.1 下各三轮 race。最长帧间隔按 RTSP、SRT、WHIP 顺序，H.264 最终对照为 151.33、150.26、150.98 ms，H.265 为 156.07、160.90、156.02 ms。备用静音图与主节目来回切换均从参数集和 IDR 开始。停 WHIP 后原编码器与另两路继续，全部停止后资源释放。GB 与鉴权 RTSP 本机同分支的 H.264、H.265 独立实解也已完成。第三方服务器与现场接收端待验。[虚拟直播验收](virtual-live.md#三路主动发布的本机解码与回收)

## RTSP 时钟与 GB TCP 热切恢复

- 同一 GB 会话换绑后，RTP 按 32 位回绕，PS 的 SCR、PTS 和 DTS 按 33 位回绕。新分支和旧分支可以使用不同的起点。`TestRebindAdvancesBothProgramAndRTPClocks` 核对双向切换、同毫秒、时钟重置、大幅前跳和自然回绕，`TestRebindKeepsElapsedVideoPause` 核对与发送间隔相符的时间差。[本机双时钟验证](verification.md#gb-换绑时的双时钟)

- 热切后需要校时的 GB 目标直接在 RTP 发送缓冲区平移时间戳。`TestShiftedTCPBFramesDecoded` 在同一 TCP 会话下对照独立重封装结果，核验 H.264 + PCMA、H.265 + PCMU、B 帧和 32/33 位回绕。`TestRTPWriterShiftedRecoveryAtClockBoundary` 覆盖 UDP 包和 TCP 批次恰在时钟字段中途被撤销。两版 FFmpeg 在本机均通过。[逐帧结果和资源](performance-soak.md#gb-热切后多目标时钟平移)
- RTSP/TCP 的输入丢包按轨与 SSRC 计数。回环注入同帧分片对调、音视频各丢一包和断线后，网关累计为 2。序号与 SSRC 同时变化时重新建立基准。UDP 在库重排后按轨、同一 SSRC 的前向缺口[独立计数](rtsp-udp-recovery.md)，视频解码链在缺口后仍从随机访问帧恢复。[注入方法与边界](test-source.md#standard-回环故障演练)
- `TestRTSPSwitchVideoSSRCWithContinuousAudio` 使用单个回环 RTSP/TCP PLAY，分别更换视频和 G.711 SSRC。修复前随机视频 RTP 时钟由 12,000 跳至 999,913,000 tick。修复后五轮 race 共实解 35 张不同的恢复画面，最大视频 PTS 步进 64.4 ms、音画差 33.5 ms。两订阅共用 PS；退订释放输入。UDP 有独立丢包与重排测试，UDP 更换 SSRC 的现场组合待验。
- `TestTCPPartialProgramStreamRecoveryDecodesWithoutReset` 在旧帧已部分送出后刷新或更换分支。发送端用零填补当前已露出长度的 PES，保留旧时间戳、不置 Marker，随后发送最新分支的系统头、映射表和含参数集的 IDR。同一个 FFmpeg 解复用器解出旧 1 张和恢复 12 张，逐帧校验。4.4.2 和 8.0.1 均通过；补齐沿用原 5 秒期限。H.264 与 H.265 B 帧 RTSP→PS 独立回归各解码 26 张，校验 PTS 差不超过 2 ms。

## v0.9.36-dev · GB 对话、热更新与慢目标

初始 INVITE 支持 CSeq 0，ACK 沿用 INVITE 序号，BYE 使用递增序号。ACK 和 BYE 按 Call-ID、双方 tag 及所选通道处理。匹配的 CANCEL 只取消尚未接受的 INVITE。UDP 重传复用原响应及 INVITE 487 的本端 tag，重传记录最多 64 条并按事务时限过期。目标替换后旧记录不影响新注册目标。

切换相同协商格式的滤镜来源时保留已建立的 GB 对话、RTP SSRC 和序号空间，切换后从随机访问帧继续并对齐时戳。一个阻塞写入只允许占用该目标已认领的帧，新分支订阅和其他目标不等待这个写入。删除正在播放的虚拟通道或新分支无名额会回收对应媒体。共享分支别名和虚拟通道变更会更新 Catalog 与工作台状态。以上由本机 SIP/RTP 回环覆盖，接收端解码另验。

## v0.9.34-dev · 点播写入与资源采样

GB 的 TCP 写失败时记录 tcp_failure，frame_bytes 与 written_bytes 为单帧的 RFC 4571 总字节和本机已写字节。socket 取自 Linux TCP_INFO、Windows SIO_TCP_INFO 或 macOS TCP_CONNECTION_INFO，可用字段随系统变化。没有可用值时省略。零接收窗口和缺失值分别展示。完整视频帧和 PS 字节只在全部写完后累计。局部写出失败会终止连接，禁止在同一字节流重送半帧。

## v0.9.33-dev · 兼容预览选帧

实时 MJPEG 的选帧窗口以首帧 PTS 为起点，标准与节流分别按每秒 8 和 4 个窗口取样。仅影响预览分支。

## v0.9.32-dev · 并发预览

Standard 和 Lite-Web 实时 MJPEG 对同一输出、同一画质复用一个解码器。原画、滤镜输出、虚拟通道按实际分支隔离。草稿、历史和成对对比单独占用预览预算。

每个直连源共享一次 RTSP 拉流。GB28181 按目标独立注册和点播，通过 RTP 发送 MPEG-PS。RTSP 可单独输出，也可与 GB 并用。原画保留视频编码和可选 G.711，标准版还可为不同输出指定同一个 H.264 滤镜模板。纯 RTSP 模式无需 SIP 监听。

## v0.9.24-dev · 手机预览背压

单路实时 MJPEG 两档均支持会话内降帧。节省流量档遇到持续积压、有效 JPEG 分片传输或前次写出达到 3.5 秒，自动模式向同源接口反馈一次。网关按最小 480 ms 间隔发送完整 JPEG，复用解码器、遮罩和缓冲区。增加一个会话 ID、认证摘要、间隔和原子开关，随预览名额释放。只降低发送量，输入解码仍在运行。手动选择、对照和历史回放独立。Chrome 桌面、390px 和只读冒烟通过，模拟分片中断后保留单连接和变化像素。现场短测见测试记录。

## v0.9.23-dev · 播放诊断与预览恢复

展开运行状态的视频源「播放诊断」，可查看输入 SPS 对应的 codec_parameter、Profile、Level IDC，以及当前浏览器对 WebCodecs、MP4 MSE 和原生 FLV 的支持声明。HEVC 分别检查 hev1 和 hvc1。此处不创建解码器，平台转码、解封装、连续出画和音画同步需另验。工作台复用既有轮询绘制帧率和码率，前 64 路每路最多 60 个样本、保留五分钟，间断超过 12 秒断开曲线。锁定清除，浏览器解码能力缓存上限 16 项。

单路实时自动预览在收到有效分片头后检测 JPEG 传输停顿。传输或前帧写出达到 3.5 秒时直接转入节省流量模式。等待首个分片头沿用首帧期限。已完成的慢帧先显示再切换。桌面和手机 Chrome 模拟测试覆盖趋势图像素、重连清理、诊断展开与刷新。桌面另测分片停滞、无头等待和慢帧留图。上一轮场景联调曾测得 3737 ms 停顿，复测通过仍需跟踪。

## v0.9.13-dev 关键帧反馈恢复

启用反馈后，网关在仍有订阅并持续收到视频包时按连接合并 PLI/FIR，每秒最多一次，每轮至多三次。FIR 重传沿用原序号，关键帧成功发布后停止重试。等待中的新订阅共用剩余次数，连续视频缺口只触发一轮输入恢复。复用视频回调，无新增常驻任务、定时器或帧缓存。本机 TestKeyframeFeedbackLossAndRecovery 使用 TCP fake RTSP 验证重试上限、重新触发和恢复停发，TestKeyframeRequestCoalescing 模拟 64 次订阅代次变化与连续丢包，TestKeyframe 系列 race 通过。每路源新增三个原子计数器（24 字节），工作台和 Prometheus 公开重试、提交失败及用满三次请求的轮数。相机响应与平台播放待验。

## v0.9.12-dev 低帧率与资源监控

Standard 实时滤镜处理 H.264 和 H.265 需要 FFmpeg 的 matroska 解复用器，内部按帧传递时间戳。GB 外发为 PS，滤镜视频输出 H.264。裁剪版 FFmpeg 需核实解复用器。

## 工作台版本与字段覆盖

Standard 和 Lite-Web 共用基本配置页面。Lite-Web 隐藏 Standard 专属的处理和控制入口。Lite 使用命令行和 YAML。三版都通过了配置字段名和结构映射回归，两版工作台另验常用表单、旧配置保留和跨版编辑。[字段、版本和保存语义](configuration-matrix.md)

| 配置区域 | Standard | Lite-Web | Lite | 当前代码入口与边界 | 尚需验收 |
|---|---|---|---|---|---|
| 来源与备用源 | 可编辑 | 可编辑 | 无工作台 | `renderInput` 编辑源 ID、RTSP/RTSPS 主备地址、TCP/UDP/auto、关键帧请求、出口地址、按需拉流、重连和读超时；凭据字段脱敏并支持显式移除 | 现场主备地址和路由，逐项核对接收端恢复 |
| 队列与 PS 参数 | 可编辑 | 可编辑 | 无工作台 | `renderQueue` 编辑帧/字节/时间预算、会话上限和 PS mux rate；Standard 页面另提供录像开关与配额 | 极端关键帧、超预算策略和部署输出行为需结合运行指标验收 |
| GB28181 目标与 SIP/RTP | 可编辑 | 可编辑 | 无工作台 | 目标 ID、SIP 地址/域/服务器 ID、设备与通道、注册身份、媒体 IP、认证、续期、Keepalive、目标计划、流模式；网络页配置 SIP/RTP 监听和端口 | 所有协议字段与多目标身份冲突/热更新影响逐项核对；接收端互操作独立验收 |
| RTSP 输出 | 可编辑 | 可编辑 | 无工作台 | RTSP 多路径或主动发布地址、Digest 凭据和滤镜绑定；敏感值脱敏且可明确清除 | 多路径隔离、发布端重连和接收端能力 |
| SRT、WHIP | 可编辑 | 隐藏 | 无工作台 | `filterEnabled` 只在 Standard 开启 SRT/WHIP 页面和对应滤镜绑定 | fake peer 组合与真实服务器/浏览器互操作 |
| 滤镜模板、图层与编码参数 | 可编辑 | 隐藏 | 无工作台 | Standard 的滤镜页包含编码器、画幅、FPS、码率、GOP、静音、占位、图层及场景；输出目标可选原画或模板 | 全部字段枚举逐项对照 schema、解码像素、热切会话、资源和 fail-closed |
| 场景导演与计划 | 可编辑 | 隐藏 | 无工作台 | Standard 的 `director.js` 和 `/api/director` 支持运行时场景、时间轴编辑与配置计划；告警和可选 MQTT 触发按配置启用 | 真实输出持续画面、素材视频播放、完整多轨曲线和冲突恢复 |
| 数字视角 | 可编辑 | 隐藏 | 无工作台 | 精确查看原画、滤镜或虚拟通道，管理独立视角库并按分支调用裁剪预置位，支持页面巡航与网关巡航。原画支持历史回看、定时截图及裁剪 | [本机 WebCodecs 和 MJPEG 验收](digital-view.md#本机回归)。Lite 系列仅保留库数据。平台接收端另验 |
| ONVIF | 可编辑 | 隐藏 | 无工作台 | Standard 来源页配置 ONVIF 服务、凭据与 PTZ 参数。Lite-Web 状态 API 报告该能力关闭并隐藏入口 | 真实摄像机只读能力与另行授权的物理控制测试 |
| 拼接、录像 | 可编辑 | 隐藏 | 无工作台 | Standard 支持拼接源和本地循环/事件录像设置；Lite-Web 的能力状态标明录像关闭 | 多画格资源和磁盘/预录上限长测 |
| 变量与动态叠加 | 可编辑 | 隐藏 | 无工作台 | Standard 的变量中心、API、工作流和 [MQTT 变量直写](workflows.md#mqtt-变量直写) 共用存储。主、附客户端各可绑定 8 个固定变量，要求 `run --web`、集成账号和精确写授权。JSON 文字层支持字符串、数字和布尔值 | 现场 broker、外部来源时间对齐和 TTL 像素联动 |
| 工作流与受限脚本 | 可编辑 | 隐藏 | 无工作台 | Standard 提供图编辑、参数表单、受限表达式、版本、调试和 YAML 交换。可由认证 HTTP 和受许可 MQTT 输入触发 | 工作流定义和网关配置分别管理，真实 broker 与工业适配器部署单独验证 |
| 品牌、网络、运行时资源、Webhook | 可编辑 | 可编辑 | 无工作台 | 共享网络/日志/品牌/Go 资源参数与 Webhook 页面；资源模式只填入建议值，不代表测得容量 | 不同设备浏览器、大规模接收方和资源限额实测 |
| 保存与运行检查 | 可用 | 可用 | 无工作台 | 工作台有保存、脱敏导出、配置校验、变更预览、环境试运行、应用、历史和回滚入口。秘密默认隐藏，部分敏感字段可显式清除 | 每个页面的权限、重启判定、失败回滚与操作审计逐项回归 |

字段清单覆盖 50 个结构的 440 个命名 YAML 标签。逐项验证还包括表单输入、条件显隐、媒体效果和部署环境。`edit` 模式允许 Lite-Web 保存部分跨版模板并标明运行所需版本，`run --web` 在保存和回滚前检查运行能力。

## RTSP 输入与媒体分发

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| RTSP 客户端 | 解析 RTSP、RTSPS 地址。`rtsp_transport` 可选 `auto`、`tcp`（交错传输）或 `udp` | 每个源同时最多建立一个 RTSP 客户端。自动模式下，UDP 收不到媒体时可切换到 TCP。 |
| 拉流时机 | 默认常驻拉流，可启用 `on_demand` | 按需模式在首个活动会话出现时拉流。最后一个活动会话结束后，空闲达到 `idle_timeout_seconds` 才断开。 |
| 关键帧请求 | `keyframe_request` 支持 `off`、`auto`、`pli`、`fir` | 默认关闭。自动模式依赖 SDP 反馈声明。RTCP 请求每连接每秒最多一次，实际响应取决于相机。 |
| 主备切换 | `backup_url` 配置备用 RTSP 或 RTSPS 输入 | 断开或超过首画期限时换路，连续失败时交替退避。稳定的备路定期探测主路，试播以完整随机访问帧为准。状态 `using_backup` 标明当前选择。换路时通知等待重试的滤镜，按新尺寸复检遮罩后才开放画面与音频。本机 Standard 已验 H.264、H.265 Main 8 位和带 B 帧的 H.265 Main10 输入分别在 320×192 与 160×96 间切换，单一 GB 对话接收 H.264 和 PCMA。[主备回切和遮罩越界实解](source-recovery.md#h265-主备输入与-h264-受保护输出) · [Main10 展示顺序](source-recovery.md#hevc-main10-与-b-帧的主备切换) |
| 工作台视频预览 | Standard、Lite-Web 复用 PS 队列，通过 WebCodecs 解码 Annex B 视频。局域网 HTTP 可用 FFmpeg 输出 MJPEG，单画面实时预览支持 960 宽 8 fps 或 480 宽 4 fps 上限 | 每次预览占用所选分支一个订阅名额。HEVC 解码依赖浏览器、系统和硬件。预览仅传视频。 |
| 视频 | 从 RTP 解包一路 H.264 或 H.265，同时存在时优先选 H.264 | 从 SDP 和码流缓存 SPS、PPS，H.265 还缓存 VPS。漏发 Marker 时以下一个时间戳确认上一张完整画面，禁止跨时间戳拼接未结束的 FU。随机访问帧需具备完整参数集。解码前按同一 RTP 时间戳限制分片累计量，解码后含 Annex B 起始码的单 AU 不得超过 8 MiB，超限帧在状态和指标中计数，并等待下一可解码随机访问帧。 |
| 音频 | 可选一路 G.711 A-law 或 μ-law | 缺少匹配音轨时仅转发视频。交错 TCP 对[同一发送方时钟重置](rtsp-udp-recovery.md#交错-tcp-的-g711-时钟重启)等待相邻两包确认，忽略重复和迟到包。单个 G.711 包超过队列总字节预算时丢弃该包，保留排队画面和视频恢复标记。[回环与慢端解码](performance-soak.md#ps-批量读取音频与慢端恢复) |
| 异常恢复 | 首次连接、重连或视频 RTP 序号中断后，等到随机访问帧才恢复输出 | 单独丢失音频包时视频继续。首帧之后若视频停顿达到 `read_timeout_seconds`，即使音频仍在到达也会重连。本机 H.264 主备分辨率不同、输出尺寸相同时，同一 GB 会话中已验遮罩、黑帧保护及回切。[实解回归](source-recovery.md#2027-01-02-主备变更分辨率时的-gb-遮罩和恢复) |
| MPEG-PS 分发 | 同一源同一输出版本的 GB 和预览会话共享一次 PS 封装。编码单元分支可直接供 RTSP 或处理任务订阅 | `max_sessions` 按每个扇出器合计 PS 和编码单元订阅。等待 ACK 的 TCP 会话占名额，激活后才接收和缓存媒体。 |
| PS 复用速率 | 源的 `ps_mux_rate_kbps` 范围 0–1,677,721。默认 0 沿用 `program_mux_rate=6106`，单位 50 字节/秒 | 按实际码率和突发量选择声明值。系统头 `rate_bound` 至少为 26234，且覆盖该声明。实际发送速率取决于源和带宽。 |
| 大关键帧 | 默认 `queue_size=64`、`queue_max_kib=2048`、`queue_max_ms=500`，分项限制排队帧数、有效字节和应用层队龄 | 每个目标队列最多额外保留一个达到或超过预算的随机访问帧，新的大随机访问帧会替换旧大帧。其他帧仍计入常规字节限制。最大 AU 为 8 MiB。观察状态中的 `oversized_frames`、`oversized_access_units` 和 `overflows`。输入超限指标为 `streambridge_rejected_oversized_access_units_total`。回环已验 4K 突发、慢 TCP、5 fps 长 GOP 和超限帧恢复。[接收端实解](verification.md#双-gb-慢端4k-突发与长-gop) |
| 开始发送 | 源已就绪时，`stream_mode: auto` 等下一个随机访问帧，`main` 立即转发后续帧 | `main` 模式在下一个随机访问帧前可能花屏。队列溢出或帧过期造成视频丢失后，两种模式都等随机访问帧恢复，其他会话独立发送。 |

## GB28181 信令与媒体输出

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| SIP 注册 | 通过已绑定的 UDP 套接字发送 REGISTER 和 MESSAGE 心跳（Keepalive），处理 401/407 Digest 和 423 Min-Expires。代理与注册服务可依次要求认证，各自独立计数，每一方每次交换最多接受一次同 realm 的 `stale=true` 新 nonce | 每个目标的 REGISTER 在重试、续期和注销时沿用 Call-ID，递增 CSeq。有效期依次取匹配的 Contact 的 `expires`、响应头 `Expires`、请求值。到有效期的 2/3 时续期。 |
| 定时注册 | 每个 GB 目标可选 `schedule`，进入窗口开始注册，退出后关闭该目标的已有会话并对有效租约尝试注销 | `time_zone` 使用 IANA 时区，`days` 按开始日匹配，跨午夜延续至次日，截止分钟排除。约每 15 秒检查一次。窗口外目标状态为 `scheduled`，对应指标 `streambridge_outside_schedule` 为 1。 |
| SIP 路由 | 来源 IP 须匹配 `server`，From 用户名须匹配 `server_id` | Request-URI 和 To 中存在的用户标识均须与同一目标匹配，可用注册、设备或通道 ID。XML 中的 DeviceID 对应设备或通道 ID。多个目标均匹配时用来源端口消除歧义。 |
| UDP 应答 | 单监听按 sipgo 事务分发。空 `rport` 使用实际源端口，省略时使用 Via 端口 | INVITE、CANCEL、无状态 400 走同一回包规则。事务释放时清除索引。重复请求和注册响应可更换来源端口，设备身份仍按原请求校验。[回环验证](sip-port-soak.md) |
| SIP 对话 | INVITE、ACK、BYE、CANCEL | 用 Call-ID 和双方的 tag 标识对话。ACK 须在 5 秒内到达并沿用 INVITE 的 CSeq 序号，超时释放会话。BYE 序号须递增。CANCEL 仅匹配尚未完成的 INVITE 事务。未知对话的 BYE 或迟到的 CANCEL 返回 481。 |
| SDP 协商 | 单个 `m=video`，采用 `RTP/AVP` 或 `TCP/RTP/AVP`，网关回答 `sendonly` | 从邀约中选择动态负载类型（96–127）的 `PS/90000`，PT 96 可省略 `rtpmap`。邀约提供有效的 `y=` 时沿用其 SSRC。 |
| RTP 目的地址 | 限于注册服务器的 IPv4 地址或目标 `media_ips` 中列出的 IPv4 地址 | `media_ips` 仅用于授权媒体接收地址。SIP 来源仍按 `server` 校验。 |
| RTP/UDP | 每个会话从配置的本地 RTP 端口范围分配端口 | 网关将 PS 封装的 RTP 包发到 SDP 指定的接收端口。 |
| 主动 RTP/TCP | 按 RFC 4145，平台提供 `passive` 或 `actpass`，网关回答 `active`、`connection:new` 和端口 9 | 网关只负责主动连接。收到匹配的 ACK 后，使用系统分配的本地端口连接平台。按 RFC 4571 在每个 RTP 包前写入两字节大端长度。匹配的 BYE 或对端关闭 TCP 均释放会话。 |

### 信令与播放故障定位

工作台、认证状态和 Prometheus 按目标分别统计注册、心跳及目录确认。目录查询的 200 和回复所有页后的确认是两个时点。[字段与回归](playback-timeline.md#注册与目录确认)

| 现象 | 诊断字段或响应 | 互操作检查 |
|---|---|---|
| 目标收不到邀请 | 全局 `unmatched_invites` 增加对应 404，`oversized_invites` 增加对应 413 | 核实时间窗口、SIP 来源、平台身份、请求中的本地标识和请求大小。 |
| 已匹配但邀请失败 | 目标 `rejected_invites`、`last_rejection`、`last_reject_unix` | `sdp` 或 `media_ip` 对应 400，核对 PS 负载和媒体接收地址。`rtp_unavailable` 对应 503，核对本地端口和订阅上限。 |
| 2xx 之后黑屏 | `accepted_invites`、`pending_acks`、`ack_timeouts`、`confirmed_calls`、`media_errors` | 查看 ACK 的 tag 与 CSeq 是否匹配。主动 TCP 还要核对平台是否正在接收连接。媒体错误包含拨号和写入失败。 |
| 首帧慢或只显示一帧 | `first_frame_wait_seconds`、`first_video_ms`、`video_gap_seconds`、`max_video_gap_ms` | 分别核对首次写出与后续进度，再查接收端参数集、解码顺序、画面变化、音频是否持续和缓冲。 |

诊断 JSON 的 `playbacks` 保留最近 64 次邀请，使用 `started_unix_ms` 定位开始时间。各里程碑相对收到 INVITE 的时间以毫秒计，0 表示发生在第一个毫秒内，缺少该字段表示尚未发生。目标汇总中的 `first_video_ms` 则从 ACK 计时。

- `sdp_ms` 标记解析成功。`answer_ms`、`ack_ms`、`connected_ms` 分别对应发出 200 应答、收到匹配 ACK 和 TCP 媒体连接建立。UDP 媒体可能早于 ACK 发出。拒绝和回收可查 `sip_status`、`reason` 与 `closed_ms`。
- `wait_keyframe_ms` 标记开始等关键帧，`keyframe_ms` 表示发送端取到首个视频随机访问帧。`first_video_ms`、`second_video_ms` 和 `last_video_ms` 标记整帧写完，`video_gap_ms` 表示距最后一帧的时间，`max_video_gap_ms` 记录相邻已完成帧的最大间隔。`recoveries` 统计起播后因中断而跳过依赖帧的恢复次数。
- `queue_peak_frames` 记录入队时的帧数峰值，点播换订阅后保留历史最大值。各次溢出、丢弃和恢复见 [队列统计](queue-observability.md)。`tcp_write_ms` 是当前整帧写入已耗时间，`max_tcp_write_ms` 是本次会话峰值。每次写入耗时达到 100 毫秒计入 `tcp_slow_writes`，包括因关闭而中断的写入。写入超过 5 秒可见 `tcp_timeout`。
- 工作台随网关运行时，`GET /api/gb/tcp` 由编辑或全局只读账号按邀请编号和起始时间查询当前 TCP 连接。Linux 回环覆盖写中、已提交、旧编号与 BYE 后失效。Windows 和 macOS 有平台实现，现场读数待核对。[按需 TCP 观察](playback-timeline.md#按需-tcp-观察)

目标写入计数反映网关到本机套接字这一步。若平台再转成 HTTP-FLV、HLS 或其他格式，需确认平台是否转码、实际交给终端的编解码器、封装和位深。工作台使用 WebCodecs，平台网页可能使用 MSE 或其他解码路径。核验 4K H.265 时应在相同时间段对照输入、网关输出、平台返回的媒体和浏览器渲染帧。[现场诊断步骤](architecture.md#现场定位首帧等待和播放停顿)

## RTSP 输出与视频处理

| 能力 | 当前实现 | 条件与边界 |
|---|---|---|
| RTSP 服务 | `rtsp_outputs[].path` 在共享的 `rtsp_listen` 上提供多路径服务，逐路径 Digest 鉴权，RTP 走交错 TCP | 首次 DESCRIBE 或 SETUP 最多等待约 12 秒获取含参数集的随机访问帧。长 GOP 和编码器排队可能导致 503。仅查询描述的共享路径在空闲 10 秒后释放订阅，延迟 SETUP 会重新校验路径与凭据。[回环复测](rtsp-idle-lifetimes.md) |
| RTSP 多读者 | 同一路径共享一个上游订阅。首次 PLAY 和暂停后恢复的读者单独等待关键帧，已播放的读者继续收流 | PLAY 的 `RTP-Info` 提供轨道 URL。参数集变化时刷新 SDP 并延续 RTP 序号。编码或音轨格式改变时需重新协商。 |
| RTSP 主动发布 | `publish_url` 指向 RTSP 或 RTSPS 服务，使用 ANNOUNCE 和 RECORD，支持 H.264、H.265 和 G.711 | 同一项只选 `path` 或 `publish_url`。发布端等待可解码关键帧，连接失败或参数集变化后重新建连，退避 1–15 秒。 |
| 视频处理 | Standard 使用 FFmpeg，输入 H.264 或 H.265，输出 H.264、YUV 4:2:0。可选 `libx264`、`h264_nvenc`、`h264_vaapi`、`h264_qsv`、`h264_v4l2m2m`、`h264_videotoolbox`、`h264_rkmpp` | 硬件编码需具备对应驱动、运行库和硬件。G.711 可直通，`mute` 可静音。可选 `placeholder_seconds` 启用静音黑色占位帧，生成黑帧需要 `libx264`。 |
| 定时场景与场景导演 | `filters[].scenes` 按分钟匹配；Standard 另支持 `director_scenes`、Web/API set、insert、overlay、fault、取消/续期、计划和告警触发。全幅视频图层支持摄像机、静音、素材音轨和混音策略。 | 导演场景活动热切换通过本机 Live Gateway/RTSP 像素回归。素材音频使用本地合成文件测过四种策略和恢复。完整多轨自由布局与真实互操作仍待核验。持续遮罩放在永久图层。 |
| 多画面 | Standard 使用 FFmpeg `xstack` 和 `libx264`，将 2–4 个 H.264/H.265 直连源合成为 H.264。允许重复引用同源以生成独立裁剪画格 | `audio_source` 省略时静音；指定拼接内来源 ID 时，仅透传该来源的一路 8 kHz 单声道 G.711 A-law/μ-law，保留 90 kHz PTS 并按共同拼接起点对齐。不做混音。等待随机访问帧时丢弃音频，不让音频等待阻塞视频。音频丢包、过期或乱序只丢弃音频；所选来源重连且格式兼容时自动恢复。音频 codec 变化需要重启拼接 worker 更新 PS 流映射。每个唯一来源保持一个有界访问单元订阅，画格重复不增加订阅。输出宽高为 64–1920 的偶数且总像素最多 2,073,600，1–30 fps，64–20,000 kbit/s。 |
| JPEG 截图 | 工作台 `GET /api/snapshot` 按请求订阅下一个视频随机访问帧，交给本机 FFmpeg 生成 JPEG | 同时只处理一张。约 9 秒超时。预览和截图各用一个订阅名额，`source` 使用源 ID 或 `源ID/滤镜ID`。 |
| 控制台检测状态 | Standard 的 `GET /api/detections/status` 返回当前滤镜预览的归一检测框、代次和 TTL | 编辑、通用只读及持有该精确滤镜预览授权的账号可读。采样和写入需编辑权限。轮询不启动拉流、解码或编码。 |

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
- 传入同一路滤镜 JPEG 采样令牌 `sample_token` 时，提交的是最终画幅像素框，在工作台显示。此模式支持模型跟踪 ID、遮罩相交排除和无重启 TTL 更新，禁用 `snapshot`。采样令牌、源连续性和输出代次由网关校验。[接口与权限](live-console.md#检测框和跟踪)
- 高频文本可经 `POST /api/overlay` 或 MQTT 更新模板引用的 `.txt` 素材，最大 1024 字节 UTF-8。结构化数据可经 `POST /api/overlay/data` 或 MQTT 更新 `.json` 素材。活动滤镜按帧检查，检查间隔至少 250 ms。多个模板引用同一文件时共享更新。

滤镜异常时，该分支停止真实画面输出或按配置显示黑色占位帧。录像和多画面读取各自的源图像。接收方需要遮罩时，应逐项核对实际选择的输出版本，以及预览、截图和录像的访问范围。[隐私边界](architecture.md#隐私边界)

## 可选标准版输出与录像

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| SRT 输出 | MPEG-TS over SRT，支持 H.264/H.265，及可选 8 kHz 单声道 G.711 A-law/μ-law | G.711 使用 MPEG-TS private-data stream type `0x06`、`G711` registration descriptor 和 `private_stream_1` PES，沿用源 90 kHz PTS。此注册载荷是 StreamBridge 私有映射，接收端须显式识别 law/sample-rate/channel identification bytes；不认识此映射的播放器会显示为私有数据或忽略音频。非 8 kHz 单声道或不支持的音频只输出视频。MPEG-TS 只按完整 188 字节边界写入 SRT，并在每个访问单元结束时 flush。批量缓存最多 7 个 TS 包，不等待低帧率下一帧；payloadsize 小于 188 字节时配置被拒绝。首帧需带参数集的随机访问帧，视频断流恢复时等带参数集关键帧；音频在等待期间丢弃。断开后按退避重连。 |
| WHIP/WebRTC 输出 | WHIP SDP offer/answer，使用 WebRTC H.264 或 H.265 RTP track，可选 G.711 PCMA/PCMU 音频 track | 原画 H.264/H.265 均可发布。音频仅接受 8 kHz、单声道 G.711 A-law/μ-law，时间戳从源 90 kHz PTS 换算到 8 kHz。接收端必须在 SDP 中接受源编码，否则会话失败，不做隐式转码。等待完整 ICE 收集，使用到 endpoint 选出的本地路由地址，不配置 STUN/TURN 或 trickle ICE。真实 WHIP 服务仍待外部互操作验证。 |
| 循环录像 | 以关键帧为边界切换 MPEG-PS 文件 | 每路有独立目录、字节、文件数和保留期限上限。文件同步后原子改名为 `.ps`。 |
| 事件录像 | 有界预录缓存，后录从触发时间起算，截止前重复触发可延长 | 工作台同源触发，或启用 `mqtt.recording_triggers` 后向对应主题发布 `1`。预录缓存有字节上限。队列过期后等待带参数集的随机访问帧。 |
| 场景导演 | Standard 版按源和滤镜共享状态、配置图层和实时仲裁 | 工作台/API 可触发 set、insert、overlay、fault，可取消或续期。配置计划、告警条件与 MQTT 命令可启用。全幅视频图层支持 camera/mute/asset/mix 音频模式。动画关键帧覆盖 text/clock/image 位置与透明度、image 有界缩放和旋转、crop 固定尺寸平移。图片动画复用一份已解码图，并按源 FPS 与滤镜输出 FPS 较低者驱动，最高 240 fps；变换受画布大小限制。曲线控制、完整多轨合成预览、硬件资源预算和外部接收端播放仍需验证。 |
| FFmpeg 并发上限 | `filter_max_workers` 为 0–256，滤镜和多画面共享 FIFO 队列 | 0 表示不限。等待名额时不订阅源。正值时合成输出只允许拼接原图，避免下游滤镜和合成任务互相占用名额。 |

### H.265 到 H.264 的端到端边界

| 源和处理路径 | GB28181 RTP/PS 或 RTSP 输出能力 | 参数集、帧序与音轨 | 本机证据 | 外部接收端状态 |
|---|---|---|---|---|
| H.264/H.265 原画直通 | GB28181 发送 PS，RTSP 可输出或主动发布原编码；无需滤镜转码 | H.264 缓存 SPS/PPS，H.265 缓存 VPS/SPS/PPS；等待带完整参数集的随机访问帧。访问单元携带 PTS/DTS，直通路径保留源时序。匹配的 G.711 A-law/μ-law 可直通 | H.265 Main + G.711 μ-law 的 `TestRTSPH265SourceToGBDecodedPlayback` 从 fake RTSP RTP 输入经 `RTSPSource`、PS mux、fake GB SIP/PS/RTP 独立解码，四轮随机 GOP 中途点播 64 帧逐帧一致且无停帧。`TestRTSPH265BFramesSourceToGBDecodedPlayback` 生成 2 个 B 帧/组的 H.265 RTP，按 PTS/DTS 扩展后经过同一 source/PS/GB 路径，GOP 中途加入得到 26 帧且按显示顺序与 FFmpeg reference hash 完全匹配。`TestDecodedPlaybackH265` 另覆盖合成 AccessUnit 到 GB sink。 | 这些是本机 fake peer 证据，不代表真实摄像机/平台注册、平台再封装、浏览器解码或长时播放；profile/位深矩阵和现场互操作仍待验证 |
| H.265 → Standard 滤镜 H.264 → GB28181 | Filter 分支将 H.265 解码并重编码为 H.264，再由 GB 的 PS/RTP 输出路径发送 | 滤镜输出随机访问帧带 SPS/PPS，编码参数禁用输出 B 帧。输入重排仍以输入 PTS/DTS 处理。非静音时 G.711 可保留并按媒体时间线对齐，`mute` 则移除音频 | `TestFilteredH265ToGBDecodedPlayback` 覆盖回环 RTSP/RTP、FFmpeg H.265→H.264、回环 GB SIP/RTP、独立 MPEG-PS 解码及 μ-law。GOP 中途加入后 16 帧连续变化、RTP 时间戳递增。`TestMain10Live` 另测合成 4K Main10→720p H.264。`TestGB4KHEVCVideoInsertion` 用带 B 帧的 4K Main10 模拟实时输入，检查 720p/1080p H.264 连续解码、遮罩、A-law 音轨、原 TCP 对话内恢复和回收。[矩阵实测](verification.md#hevc-main10-输入) | 真实平台接收、再封装、浏览器连续解码及现场资源预算待验证 |
| H.265 → Standard 滤镜 H.264 → RTSP | RTSP path 或主动发布可绑定滤镜模板，读取滤镜产生的 H.264 variant | 同上，参数集/IDR 由 H.264 编码器产生；G.711 可保留或静音。格式改变需要 RTSP SDP 重新协商 | 滤镜编码解码及 RTSP fake-reader/publisher 有独立测试；没有单一现场证据覆盖相机→filter→RTSP reader | 外部 RTSP 服务/播放器实测待完成，不能根据 filter 单测推断互操作 |
| H.265 → H.264 → WHIP/SRT | Standard 的滤镜 variant 和输出绑定需按具体配置校验；原画协议能力与滤镜 H.264 能力分别存在 | WHIP 音频受 8 kHz 单声道 G.711 限制；SRT 使用私有 G.711 MPEG-TS 映射。滤镜音轨输出仍需检查接收端映射 | 输出 fake peer 与滤镜编码测试分别覆盖 | 未验证真实接收端对编码、音频映射和同步的组合支持 |

本机测试应区分 H.265 输入、过滤后 H.264 bitstream、GB/RTSP 封装/会话和平台回送媒体。输入端参数集和 IDR 测试不能替代输出端 SPS/PPS 与可解码随机访问帧检查。含 B 帧源需观察输入 PTS/DTS 和解码显示顺序，确认过滤输出、PS 和目标协议保持时间线。有关现场 HEVC 故障的历史背景见下文。

## MANSCDP 与摄像机控制

| 环节 | 当前实现 | 条件与边界 |
|---|---|---|
| XML 编码 | UTF-8，包含纯 ASCII 文本 | 纯 ASCII 查询和控制报文也可声明 GB2312、GBK 或 GB18030。含中文等非 ASCII 字符时须使用 UTF-8。 |
| Catalog | 先返回主通道，再按绑定顺序返回该注册的虚拟通道。各页复用同一查询的 `SN` 和全部通道数 `SumNum`，`DeviceList Num` 为本页条目数 | 主通道启用 ONVIF 时 `PTZType` 为 1，虚拟通道始终为 0。改名热应用保留注册、对话与媒体会话。 |
| DeviceControl | 支持 PTZCmd 水平、垂直、斜向移动、变焦和停止。重复控制字段、标量中嵌套动作或多个根元素返回 SIP 400，直接终止处理 | 对合法请求以 SIP 200 确认收到，另发 MESSAGE 报告执行结果。预置位、聚焦、光圈等未支持的控制返回业务 `ERROR`。 |
| ONVIF PTZ | `ContinuousMove` 和 `Stop`，支持 HTTP Digest 和 WS-Security UsernameToken。连续运动切换方向轴和变焦轴时显式将释放的轴置零，发送前设置设备超时和本地看门狗 | 要求启用 PTZ 的媒体配置、连续速度范围及独立确认的控制权限。停止请求失败时保留看门狗重试，关停时尝试补发。 |

本机 `TestDeviceControlRejectsAmbiguousXMLOnWire` 核对八种歧义输入的响应和控制器调用次数。`TestONVIFControllerUsesDigestAndAdvertisedPTZSpaces` 使用 SOAP/Digest 假端验证双向换轴、SOAP Fault、停止失败与重试。实体云台动作另行验收。

分批 Catalog 沿用单来源 MESSAGE 队列与原有工作协程。每次查询保留接收时的名称和通道快照，最多 33 项，逐页等平台确认，总时限 10 秒。每页最多 4 项。遇到 sipgo 本地发送前判定超出 1300 字节 UDP 预算时缩小本页，含认证头的重试也受相同约束。单项仍超限、平台拒绝或超时则终止该查询并记录错误。`TestLargeSharedCatalogOnWire` 本机验证主通道及 32 个虚拟通道含中文和 XML 特殊字符，普通查询收齐 11 页，401、407 分别收齐 17 页。页面数量随实际名称及认证头长度变化。`TestStopDuringCatalogPageOnWire` 覆盖未回包时取消和注销，`TestCatalogRenameKeepsLiveDialogOnWire` 核对四帧 RTP 的 SSRC、序号、时戳与载荷。

`TestCancelDistinguishesRegistrarsAfterPortChange` 在同一 IP 的两个独立注册服务使用相同 AOR 时更换 CANCEL 来源端口。完整 INVITE 事务先于端口参与消歧，正确取消和重传沿用 200 与 487 的同一本地 tag，错误 Via 返回 481。`TestRegisterProxyAndRegistrarDigestOnWire` 核对 407、401、过期 nonce 更新及注销的 Call-ID 和 CSeq。`TestRegisterDigestLimitsStaleRetriesOnWire` 验证拒绝重复 nonce、跨 realm 更新和连续过期重试。这些回环信令测试与现场平台解码分别验收。

## 构建平台

打包脚本使用 `CGO_ENABLED=0` 构建 Go 可执行文件，覆盖 Linux amd64、arm64、ARMv7，Windows amd64，以及 macOS amd64、arm64。每个架构提供 Standard、Lite-Web 和 Lite 三个变体。三个版本都支持 GB 定时注册和 RTSP 原画输出。Lite-Web 保留工作台，Lite 进一步移除 Web。ONVIF、MQTT、滤镜、检测框、拼接、SRT、WHIP 与录像需要 Standard。原画转发直接处理编码单元，启用滤镜、合成或工作台 JPEG 截图时需要本机 FFmpeg。[部署与运维](operations.md) · [流畅度和资源实测](architecture.md)

## 验证范围

### HEVC 浏览器故障的历史记录

此前一个 Windows 部署时点，摄像机曾被设置为 4K H.265，平台网页出现不支持该 codec 的播放表现，旧部署诊断中也报告过 HEVC codec ID 不受支持。与此同时 SIP 注册和 RTSP 输入帧增长只能说明对应信令与输入路径在运行，不能证明平台输出或浏览器已成功解码。随后用户明确说明摄像机已经切回 H.264。该记录只代表旧配置和旧版本的历史故障线索，不代表当前摄像机输入，也不证明切回 H.264 后平台播放正常。复测需记录当前输入 profile/位深、参数集、平台回送编码、浏览器解码路径、变化帧和最长停顿。

### 公网平台双路接收

2027-01-02 UTC，Linux Standard 从实体摄像机读取一路 1080p25 H.264 输入，两个注册身份错峰点播。两路均建立 TCP 发送会话，公网 HTTPS-FLV 分别解出 398、397 张变化帧，逐帧匹配本机输入。首轮同时请求中有一路未收到 INVITE。Windows 现场、长播与平台网页渲染另验。[采样时序和原画比对](verification.md#实体摄像机至公网平台双路点播)

### 旧版本的授权现场实测

以下两次记录仅覆盖当时的设备、平台和软件版本。

- **单路播放**。网关通过 RTSP/TCP 拉取一路主码流，完成 SIP/UDP Digest 注册、续期和 Keepalive。打开平台的 HTTP-FLV 流触发新的 INVITE，网关收到 ACK 后主动连接独立媒体服务器并通过 TCP 发送媒体。回放解码得到 H.264 视频（1920×1080，25 fps）和单声道 G.711 A-law 音频（8 kHz），观看者确认画面正常。播放结束后平台关闭媒体连接，现场未捕获 SIP BYE。
- **同一源双路并发**。两个设备 ID 在同一台 SIP 服务器上注册。两个并发的 HTTP-FLV 请求触发两路 TCP 输出，共用一条 RTSP 连接。两份样本各长 34 秒，每份解码得到 854 帧视频和 858 帧音频。平台关闭两条 TCP 连接，两次注销请求均获成功响应。

### 本地自动化测试与现场待验证项

仓库中的自动化测试使用本地 RTSP、SIP、ONVIF 和 RTP 端点，覆盖 BYE 释放对话、CANCEL 事务匹配、ACK 超时清理、Catalog、PTZ 指令转换、不同编码的 PS 封装、UDP 和主动 TCP 收发、热更新时其他对话持续收流、停帧诊断和预览分帧。弱网测试覆盖 UDP 乱序、重复和突发丢包、视频停顿重连、PLI/FIR、TCP 写阻塞与超时、慢端恢复、共享缓冲回收和循环点播。详见[本机实测与复测方法](architecture.md#缓冲复用与弱网实测)。升级与回滚使用模拟 Release、临时程序和归档文件验证。Windows CI 在原生运行器上用两个版本号构建程序，连续执行两次回退并检查版本。

本机模拟验证了时区与跨午夜窗口、定时注册后点播和退出回收、重新进入时的注册序列，以及滤镜场景切换和检测框到期。合成测试使用 H.264 与 H.265 两路本机图样，解码 320×96 拼接视频并检查两侧布局、连续画面变化、时间戳和中断后关键帧恢复。音频测试 `TestLiveMixedGrid`、`TestCompositeAudioDefaultsToMute`、`TestCompositeAudioCopiesInputPayloadAndDropsOutOfOrderAudio` 和 `TestCompositeAudioTimestampUsesJoinedCaptureTimeline` 覆盖 G.711 A-law 选择、默认静音、90 kHz 时间基准对齐、PS PTS 对应、输入 payload 所有权、乱序音频丢弃和视频恢复后音频续流。四个测试连续 5 轮通过，race 重复 2 轮通过；完整 `internal/config` 和 `internal/composite` 测试通过。重复拼接 source 仍只创建一个订阅。检测框测试在同一订阅上解码 160×96 H.264 的三个阶段，检查红框出现和消失时永久黑色遮罩持续生效。未对真实 GB/RTSP 接收端进行音频互操作测试。

现场仍需按实际通道核验 4K H.265、G.711 μ-law、平台转码及浏览器播放、UDP 媒体路由和 Catalog 处理。外部 RTSP 持续发布、真实 WHIP 服务、硬件编码和实体云台的验证取决于目标环境及相应授权。

## 监看账号

Standard、Lite-Web 可用 --web-accounts-file 开启分画面状态和监看账号，Lite 无 Web。Lite-Web 仅可监看该版本支持的原画。截图和兼容预览依赖 FFmpeg。详细权限见 operations.md。

Standard 支持 integration 服务账号，用于指定变量键读写、触发指定工作流和事件录像。Lite-Web 仅启用监看类分级账号。账户范围与接口见 operations.md。


实时滤镜处理 H.264/H.265 输入时，达到 3840×2160 像素总量即从首轮启用负载自适应选帧，输出 H.264 的帧率随处理能力变化。G.711 按源时间线对齐。原画输出不经过该分支。实测见[验证记录](verification.md)。

GB UDP/TCP 点播的 video_timing 仅统计网关本地成功写出且带接收时间的视频。无有效样本时省略。详见[点播处理耗时](operations.md#点播处理耗时)。
