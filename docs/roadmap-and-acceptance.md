# StreamBridge 持续路线与验收清单

本文件保存用户与侧聊助手完整讨论形成的目标、设计方向、工程护栏和当前验收状态。状态快照日期为 2026-12-25。阶段划分用于持续开发，不表示已完成项可以跳过，也不把外部依赖阻塞当作停工理由。最新串行回归为 Standard 776 项、Standard race 776 项、Lite race 546 项、Lite-Web race 548 项和 `go vet -p 1 ./...` 通过。素材目录有认证删除入口，删除会拒绝仍被磁盘或运行配置引用的文件。历史 ring buffer、source history 配置、脱敏帧索引 API、有界 Workflow 核心、工作流 API、临时滤镜预览、历史偏移预览和 loopback RTSP test-source 已加入源码。

详细场景导演合同见[场景导演](scene-director.md)。侧聊逐项交叉索引见[需求审计](sidebar-requirements-audit.md)。媒体协议证据见[验收清单](acceptance-checklist.md)、[架构说明](architecture.md)、[协议矩阵](protocol-matrix.md)和[测试记录](verification.md)。本文件记录跨阶段总目标和缺口。

## 状态定义

| 状态 | 需要的证据 |
| --- | --- |
| 设计或待实现 | 有明确需求或方案，代码不能仅因文档存在而标成实现 |
| 源码已实现 | 当前分支有可到达的代码路径和配置入口 |
| 本机已验证 | 对应自动化测试通过，并说明测试名、fake peer 或实际处理路径 |
| 浏览器已验证 | 真实 DOM、操作、请求、图像输出或响应式浏览器测试通过 |
| 已打包 | 本轮源码构建了指定系统与架构产物，校验和与凭据扫描已核对 |
| 已部署 | 指定版本二进制或包已部署到目标机，并确认服务和配置 |
| 现场已验证 | 已在授权设备、平台和浏览器链路上观测到用户所需行为 |
| 外部待验证 | 需要具体硬件、平台、播放器、网络或模型服务，已完成的本机部分仍单独报告 |

这些状态相互独立。fake peer 不证明现场互操作，安装包存在不证明已部署，服务启动或 HTTP 返回成功不证明媒体持续播放。

## 最高架构约束

StreamBridge 在 Windows、Linux、macOS、ARM、嵌入式和服务器部署场景都必须追求极致低占用和高性能。设备差异只影响资源预算、可选模块和加速路径，不降低效率标准。

- 保留单路 RTSP 拉流和原画直通。非转码扩展不能强制启动 FFmpeg。
- 单源与同一输出方案共享拉流、解码、素材处理、编码和 PS 封装。多个 GB、RTSP、SRT、WHIP、录像和预览目标只增加必要封装与发送成本。
- 尽可能零拷贝。访问单元和网络载荷有明确所有权。PS 与 RTP 缓冲复用后空闲收缩，不能让池化形成永久大对象驻留。
- 每个目标按字节、帧数和单调时钟排队时间限额。慢目标独立恢复，TCP ACK 积压不能让快目标追帧或卡住。
- 视频 AU 最大值为 8 MiB。超过队列预算的大关键帧必须有起播与诊断策略。
- 音频尽可能直通。音频丢包不触发视频关键帧等待。视频丢包按 SSRC 和序号缺口处理。
- 编码、复杂滤镜、拼接、录像、AI、脚本、拓扑动画和诊断历史按需启用。空闲时关闭订阅、定时器、socket、worker、编码器和子进程。
- 资源不足时优先保护核心 GB/RTSP 输出和隐私遮罩，再降低低优先级预览、分析和动画。拒绝或降级时显示原因。
- 每个平台持续记录 CPU、RSS/PrivateBytes、Go live heap、runtime sys、GC、goroutine、句柄、线程、socket、网络缓冲、首帧、延迟、停顿、吞吐和长期增长。区分 FFmpeg 子进程和浏览器内存，不能用单次 RSS 判断泄漏。

## P0 直播正确性与现场回归

| 工作项 | 当前状态 | 验收内容与边界 |
| --- | --- | --- |
| 局域网 HTTP Web 预览 | 源码有 MJPEG 兼容路径和 WebCodecs 路径，已有浏览器回归覆盖认证、取消、重开和变化帧 | 对数字 IP 的 HTTP/HTTPS、窄屏浏览器、嵌入式 WebView 和 HEVC 实测。观察变化帧、停顿和订阅回收 | v0.7.3-dev 已部署到 Windows，0.0.0.0:18080 页面 200、未认证 API 401、workflow.js 200；真实浏览器持续解码仍待观测 |
| 播放中热更新 | 有 app/filter 更新路径和部分图层、遮罩像素测试 | 逐项测滤镜参数、图层、模板绑定、场景、来源和输出配置。记录会话、SSRC/序号、PTS/DTS、音画偏移、关键帧等待和最长停顿。需重协商时明确原因 |
| 首帧后卡住、回跳和随机 GOP 入会 | 有 fake playback、关键帧、恢复、时间戳和变化帧测试 | 对用户反馈的 4K H.265 与浏览器分段验证输入、PS/RTP、平台封装、播放器缓存和解码。分别记录首帧等待和首帧后停帧。当前未有现场 4K 通道及浏览器版本的完整证据 |
| RTP 丢包恢复 | 有按 SSRC/序号缺口处理的代码和回归 | 注入 G.711 丢包和视频丢包。音频丢包不触发视频关键帧等待，视频丢包后用携带 SPS/PPS 或 VPS/SPS/PPS 的随机访问帧恢复 |
| 背压和关键帧预算 | fanout 队列有界并隔离慢目标，AU 上限 8 MiB | 覆盖字节、帧数、单调年龄、延迟 ACK、TCP 积压、队列峰值、回收和超预算关键帧策略。比较快慢目标帧间隔和恢复时间 |
| 主备 RTSP 切换 | fake RTSP 覆盖在线主路关闭、备用流随机访问/Discontinuity、`using_backup` 与 PS/状态 PTS 连续，主备 NAL marker 区分了真实来源 | `go test -race -count=5 ./internal/source` 通过 | 主路恢复回切、分辨率变化时遮罩/编码和现场设备仍需单独验证 |
| 高低负载媒体样本 | 有 H.264/H.265、随机 GOP、弱网和实际解码测试 | 增补低帧率长 GOP、4K 高码率 VBR 突发、分辨率切换、B 帧、PTS/DTS 回绕、重复点播、重连、音画差、RSS 峰值、失败率和连接泄漏 |
| Windows 资源回归 | 曾报告 RSS 51.9 MiB、Go heap 4.4 MiB、runtime 22 MiB、GOMAXPROCS 20、goroutine 18、handles 263。这些指标口径不同 | 记录冷启动、空闲 10/30/60 分钟、预览、GB/RTSP 开关、滤镜热切、拼接、注册续期、重连和慢目标。比较 WorkingSet、PrivateBytes、heap、runtime sys、GC、goroutine、handle、线程、socket、FFmpeg 子进程及 GC/空闲回落。旧 22 MiB 不是无条件基线 |
| Windows 自动回滚路径匹配 | 代码已规范化 SCM 二进制路径的大小写、斜杠及扩展设备前缀；Linux pure-function cases 与 Windows-specific `samePath` file test 已写入 | `internal/update` race 全包通过，Windows amd64 test binary 交叉编译通过；Windows-only filesystem test 仍需要 Actions/Windows runner 执行 | 现场 v0.7 更新失败的具体 PowerShell 表达式缺失，无法断定此修复覆盖其根因；Windows CI和现场更新核验尚未执行 |
| 点播黑匣子 | 状态、日志和诊断已有部分能力 | 每次点播按 INVITE、SDP、ACK、等待 IDR、首帧写出、持续输出和回收计时，标明接收端解码不可由发送端观测。低频冻结检测与环形历史必须有界并脱敏 |
| 浏览器完整播放 | fake SIP/RTP/FFmpeg/browser 只证明其实际覆盖环节 | 授权现场测解封装、H.264/H.265 profile/位深、参数集、DTS/PTS、错误、变化帧、最长停顿、音画差和连接关闭。不能修改未授权摄像机参数或云台 |

### P0 SIP 与会话事务

保持事务语义回归，不能以重新点播恢复代替修复。

- REGISTER Call-ID 固定、CSeq 递增，覆盖 Digest 重试、423/Min-Expires、有效期和重注册。
- 同一 registrar 注册身份唯一，认证用户名和 AOR 分开处理。
- 入站身份匹配设备与通道，支持白名单和合法源端口变化。
- Dialog 身份为 Call-ID 与双方 tag。ACK 使用 INVITE CSeq，BYE 递增，未知 Dialog 回 481。
- CANCEL 匹配完整 INVITE 事务。2xx ACK 超时与正常 ACK 定时器不能误关。
- 关停先拒绝新请求，再等待处理中请求并关闭媒体、注册和控制器，避免 WaitGroup 竞态。
- fake SIP peer 检查响应、头字段、定时器清理、媒体关闭和重复 INVITE。真实平台语义单独记录。

## P1 媒体能力、滤镜和工作台

### 协议矩阵一致性

| 能力 | 当前代码和本机证据 | 仍要验收 |
| --- | --- | --- |
| 单路 RTSP 输入及 GB/RTSP/SRT/WHIP/预览扇出 | 已实现，访问单元和输出分支有 fake peer 测试 | 多接收端持续帧和现场带宽 |
| GB28181 与 PS | H.264/H.265、G.711 A/U 已有源码和本机回归 | 注册、目录、点播和真实播放器 |
| RTSP Server、多路径鉴权、主动发布 | 有 server/route 与 fake reader/publisher 测试 | 多路径权限隔离和外部接收器 |
| SRT | 原画支持 H.264/H.265。8 kHz 单声道 G.711 A/U 使用 private-data/G711 registration 与 PES 私有映射 | 接收端必须识别该私有映射，普通播放器可能忽略音轨 |
| WHIP/WebRTC | 原画视频支持 H.264/H.265，可发送 8 kHz 单声道 G.711 A/U。其他声道、采样率与音频编码受限 | 真实 WHIP 服务、NAT/TURN、ICE UDP、防火墙和浏览器 |
| 滤镜编码 | 共享滤镜输出目标以 H.264 为主，同方案多个目标复用 | 各目标音轨、平台与 UI/YAML/API 声明一致 |
| 浏览器预览 | WebCodecs 和 MJPEG 兼容回退存在 | HEVC profile、位深、浏览器、显卡和嵌入式 WebView |

代码、YAML、API、Web 文字和协议矩阵同步。每个编码/音频/封装/目标组合至少有 fake peer 测试，宣称端到端支持时须有真实接收端证据。

### 滤镜和素材

| 功能 | 已有实现范围 | 逐项验收 |
| --- | --- | --- |
| 文字、中文、时间 | 有文字/时钟图层和动态文字更新 | 中文字体、时钟变化、位置、字号、顺序及播放中热更 |
| 图片、视频、文本和字体素材 | Standard 受控目录源码已支持 List、Probe、原始文件导入、图片读取和单 Range 视频 GET/HEAD。工作台可选 PNG/JPEG、视频、TXT、JSON、字体并导入 | 导入按类型限流、容量、超时，原子无覆盖发布，视频元数据有界缓存；Chrome smoke 用合成 H.264 MP4 实际解码首帧。素材导入、浏览器视频预览不是网关场景播放，导入要求服务账号可写 STREAMBRIDGE_ASSETS |
| 隐私遮罩 | 有永久图层和配置校验 | 逐帧解码像素，故障、分辨率变化和热切换 fail-closed |
| 色彩和几何 | 有亮度、对比度、饱和度、旋转、镜像、裁剪与变换 | 每项 UI/配置值、边界、组合顺序、实际像素和恢复 |
| 模糊与增强 | 有 box、mosaic、sharpen、denoise、dehaze 等图层 | 覆盖 UI/配置枚举、尺寸、边界、CPU 成本和错误恢复 |
| 编码控制 | 有部分输出分辨率、帧率、码率项 | profile/位深、切换关键帧、音画同步、编码失败和准入 |
| 模板与分配 | 有滤镜模板、导入导出和目标关联 | 模板预览、复制、微调、排序、启停、自定义、原画对照、兼容编码和资源提示 |
| 视觉回归 | 有真实编码/解码 filter visual 测试 | 固定图/运动视频覆盖枚举，测试选择、编辑、保存、热更新、预览、像素、隐私保护、恢复和 CI |

素材 catalog 源码测试覆盖 PNG/JPEG/TXT/JSON/字体、MP4/MKV/TS、路径/symlink、ffprobe限额、原子导入、重复文件不覆盖、中断清理、单Range/HEAD/多Range拒绝和并发读取。单文件上限按图片8 MiB、视频256 MiB、文本/JSON 1 KiB、字体8 MiB，目录1 GiB/128项、导入1并发、视频读取2并发。FFmpeg 子进程没有跨操作系统硬RSS限制，仍需 Windows ffprobe 实机资源测试。工作台视频预览限定单次64 MiB并受认证、Host/Origin与CSP保护。当前窗口 Standard 包/安装更新状态见下方现场表。

### 专业工作台与场景视觉

- 盘点全站页面并统一品牌、颜色、字体、栅格、间距、信息层级、图标、动效、加载/空/错状态。
- 首页可视拓扑从源、RTSP 输入、原画/滤镜分支到各目标，显示码率、FPS、延迟和错误。拓扑绘制与动画由浏览器承担。
- 预览、右侧属性面板、底部可排序图层栏组成工作区。滤镜模板库支持效果预览和原画对照。
- 编辑文字、图层、颜色、透明度、遮罩、裁剪和模板参数时，工作区必须同时显示该来源的连续原画和当前草稿效果。效果预览应走与目标输出相同的滤镜图和编码参数，配置变化在编辑预览中快速刷新；草稿只作用于预览，只有点击「应用配置」后才改变正式目标。提供同一时间点的并排对照、滑动对照和静态参考图对照，并明确标注帧时间、输入源、草稿/已应用状态及浏览器解码限制。用户切换模板或目标时保持原画可见，不因编辑动作重连正式 GB Dialog、RTP 或 RTSP 输出。
- 预览与正式分支共享源拉流、解码素材和可复用处理资源。预览订阅、待处理草稿和独立编码任务有明确并发与内存上限，离开页面或锁定时取消并回收；资源不足时暂停或拒绝编辑预览并说明原因，不影响正式输出和隐私遮罩。预览不得用静态绘图冒充处理后的视频帧，静态参考图只用于用户显式选择的静态对照。
- 场景画布支持拖动、缩放、吸附、对齐、多选、分组、锁定、隐藏、复制、撤销重做、百分比坐标、锚点、透明度和关键帧曲线。
- 浏览器交互热点与烧录视频图层分开。热点只执行已授权动作。
- 主题、Logo、产品名由配置/Web/API 共用 schema；切换品牌不重连媒体。Logo 图片通过认证同源接口读取。
- 桌面和移动浏览器验证密度、触控、键盘、焦点、对比度、错误反馈和页面开销。
- 实时编辑预览验收逐项观察参数连续变化、文字中文与时钟变化、图层顺序、图片透明、隐私遮罩、几何/颜色效果、模板切换、输入分辨率变化和取消/恢复。使用同一帧或可关联的连续帧做原画对照，确认效果预览真实解码、正式目标在未应用前保持旧效果、应用后输出按关键帧切换且音画时间戳连续。记录预览启动耗时、最大刷新间隔、卡顿、CPU/RSS/Go heap、FFmpeg 进程、会话数和离页释放。

## 自动化、变量与外部数据

| 能力 | 当前状态 | 验收合同 |
| --- | --- | --- |
| 统一配置与运行时入口 | YAML/API/Web 使用共享配置校验；Standard Web 已接入同步有界 Workflow API | `internal/automation/workflow.go` 支持有界节点/载荷/历史、事件去重、trailing debounce、cooldown、重试上限、单次 context 超时和并发上限。`/api/workflow` 已提供同源认证的节点列表、执行历史和受控变量/录像/场景触发，仍未接入 YAML 工作流定义或外部 broker |
| 变量中心与动态图层 | 有界 store、editor API/Web 已实现，web namespace 的 JSON text layer 可声明 data.variable: web:key，set/CAS/increment/delete同步更新文件；服务期间单个有界轮询器检测TTL到期并清空陈旧值 | automation/editor tests覆盖CAS、int64精度、TTL/容量/XSS；Chrome smoke覆盖变量操作。变量绑定单文件/单变量且字段固定 value，暂无多namespace入口、事件订阅、持久化及外部来源一致性 |
| 外部数据 | 有 MQTT/Webhook、认证有界 HTTP JSON Workflow 输入和最多 8 个 MQTT 客户端，另有独立 Python Modbus TCP 与 OPC UA 只读采集器及 fake server 测试 | `/api/workflow/input` 复用 Workflow 的事件去重、冷却、重试、超时、并发和执行历史，使用 16 KiB 请求上限与幂等键。每个 MQTT 客户端独立 Broker/ClientID/主题前缀并共享有界处理路径。RabbitMQ、WebSocket、TLS 客户端身份、离线缓存、统一权限/时间对齐、Modbus RTU/串口/CAN及OPC UA认证会话仍待实现 |
| 规则与脚本 | 有 Director API 与受限动作 | 脚本/表达式限制超时、CPU、内存、并发、网络权限并记录审计、重试、去重、防抖和限频 |
| 临时上下文 | 有变量 store 可复用 | TTL、字节、namespace/租户隔离，区分短期内存和可选持久化 |
| 日历和任务 | 目标、滤镜、Director schedule 增加 include/exclude ISO 当地日期，weekly/date union、date-only、exclude veto、overnight start-date 和 DST 语义已实现 | config/app race tests 覆盖有效/无效/重复/冲突日期、跨午夜与 America/New_York 跳时/重复时段；Chrome Director smoke 覆盖日期字段写入 | `docs/calendar-schedule.md`；具体连接器调度错过执行补偿、时区数据库版本影响和现场节假日日历仍待运行时场景验收 |
| 可视化工作流 | 完整 Node-RED 类运行时未证明；有界同步 Workflow 核心、轻量 Web/API 入口和无副作用单节点载荷检查已实现 | workflow 核心支持节点/载荷/历史容量、事件去重、防抖、冷却、重试、超时与并发上限。编辑器 API/Playwright 测试覆盖认证、同源、载荷结构和变量类型校验、调试不执行动作、受控变量动作和重复事件；仍需工作流定义持久化/版本、模拟输入、暂停/恢复、隔离回放、可视化编排与外部动作 |
| 方案包 | config/filter import/export 不等于完整业务包 | 脱敏包含布局、滤镜、素材、变量、规则、工作流、录像与主题，并检验版本、签名、兼容和回滚 |

脚本或协议 adapter 不得在视频每帧路径执行。核心 GB/RTSP 不得受脚本、AI 或工业网关拖垮。

外部连接管理与业务上下文继续保留完整对话细节。多个 MQTT broker 和 RabbitMQ/HTTP/WebSocket 使用独立连接 ID、TLS/认证、客户端 ID、心跳、超时、自动重连、并发上限、有界队列、重试/离线缓存和收发/错误状态。消息处理遵循 MQTT QoS、RabbitMQ publisher confirm 与 consumer acknowledgement、HTTP 幂等键、指数退避、过期和死信策略。每个 destination 单独报告投递结果。

脚本工作室要求受限语法高亮、中文补全/API 帮助、代码模板、错误定位、热更新、版本与回滚、按业务 API 的权限调用、模拟输入和解释执行路径。优先事件驱动与预编译。具体语言、浏览器编辑器依赖和预算须基准比较后确定，不把提案中的单次时间或并发数固定成不可修改要求。

上下文按全局、租户/项目、设备、业务流程、单次任务和脚本隔离。支持具容量的字符串/数值/布尔/JSON，计数器、列表、集合、有界队列、ring buffer 和时间窗口。共享更新采用 revision/CAS 或原子计数，暴露 TTL、剩余时长、来源、权限、可选持久化、历史/变更通知和总空间。跨多个 MQTT、RabbitMQ 与 HTTP 调用的数据应有业务实例 ID、过期策略和清理。临时图片/二进制另走受控文件存储，不直接混进无界变量。

可视化工作流目标包括节点级模拟输入、查看中间值/路径、单节点运行、暂停/恢复、重试、消息去重、防抖/限频、执行时间分位、错误、事件历史、隔离回放与版本恢复。条件模板要有滞回和清晰的恢复语义。运行时动作包括文字/滤镜/场景/目标启停、截图、录像、消息与 Webhook，但每种动作都继承权限、容量和会话影响说明。

## P2 场景编排与复合媒体

历史索引、PS 导出和关键帧对齐的 10 秒浏览器预览支持受限 offset_seconds 时间窗口。工作台可选最近、5、10、30、60 秒偏移。WebCodecs 使用有界帧记录，HTTP LAN 使用有界 FFmpeg/MJPEG 回退。现场设备和浏览器解码仍待核验。

详细状态由[场景导演文档](scene-director.md)维护。持续验收至少包括：

- 常驻场景、临时插播结束恢复、带 TTL 图层及断流/告警场景。
- 优先级、冷却、防抖、延时、持续期、取消、续期与确定恢复目标。
- 声明式动画时间线，输出相对坐标和单调时钟，控制位置、缩放、裁剪、旋转、透明度、缓动、循环与过渡。
- 预览与属性面板、素材库和校验、场景复制、多轨图层时间线、目标分配、资源提示、原画对照、草稿、dry-run、模拟、应用和撤销恢复。
- 时间轴需有播放、暂停、逐帧、实时预览和曲线控制。画布对象支持多选、吸附、对齐和锁定。视频素材与图片素材只从校验过的受控目录使用，检查格式、尺寸、时长、FPS、码率和资源成本。音频明确选择摄像机、静音、素材音轨或混音。
- 状态显示待应用、运行中、等待关键帧、冲突、资源不足、插播剩余时间和恢复目标。
- 向导与专家模式已接入源码和 fake Chrome smoke。向导按常用目的创建草稿，视频从受控目录 probe 后选择；完整模板库资源成本估算仍缺。普通场景不调用物理 ONVIF PTZ。
- 同 source 可被多次引用到合成画面，每个 tile 独立裁剪/缩放/旋转/镜像/滤镜，同源素材共享。另有源级虚拟通道第一阶段，配置 `virtual_channels` 后可通过 `source#channel` 订阅同一 RTSP Fanout 的有界 crop variant，支持独立 ID、区域、输出尺寸、滤镜绑定和 status 几何/active/PTS。多源输出同步时戳与音轨，断流有占位。独立 GB Catalog、权限、录像和数字 ePTZ 仍待实现。
- 同源当前与历史时间点通过有界内存访问单元 ring buffer 提供事故上下文。history 配置按时间/字节/帧数限额，认证索引和 PS 导出可用 offset_seconds 选择 0–3600 秒以前的 10 秒窗口，工作台提供最近、5、10、30、60 秒偏移。另有关键帧对齐的 WebCodecs 帧记录与 HTTP MJPEG 回退，本机 range、鉴权、上限和 EOF 路径已验证。它不是 GB 平台点播，现场解码仍待核验。高分辨率源可拆虚拟通道，各自有输出、录像、权限、滤镜和 Catalog。数字 ePTZ、数字预置位和巡航与实体 PTZ 隔离。
- 支持主备摄像机自动切换，并验证回切、关键帧、输出时序与遮罩保护。

场景 schema/API/仲裁和部分 layer UI 有本机证据。Standard 全画幅受控视频层由 fake FFmpeg 解码验证素材替换、PTS连续、EOF恢复和后置遮罩。素材音轨/混音、完整自由布局、多轨动画、完整模板库成本估算、完整资源验收和真实现场播放需分别追踪。

### 测试源和资源总览

- Standard 的 test-source 命令提供受 Bearer 保护的 MJPEG motion、colorbars、grid 和 timecode 图案，也支持受控目录中最多 64 个 PNG/JPEG 帧的有界循环（每帧 8 MiB、总计 32 MiB）。另有仅 loopback 的 RTSP/TCP H.264 `/test/live` 测试源，视频为 320×180、10 fps、Constrained Baseline、无音频，支持 Bearer/Digest 和最多 4 个客户端。它可用于浏览器、预览、弱网诊断和本机 RTSP 输入回归，不连接真实设备。校准图、文件视频循环和模拟业务数据输入仍待实现。
- 一键链路诊断标明输入、处理、目标、浏览器以及发送端不可观测的接收端阶段。
- 资源中心展示拉流、共享编码、目标 CPU/RSS/延迟和预算，降级/恢复有明确原因与有界动作。
- AI 可选本地或远端抽帧推理，抽样/限流/隔离，结构化结果联动检测框、数字放大、录像和工作流。对象/区域、仪表和质量检测需对应模型和设备实测。

## P3 平台、规模化和可选能力

- QSV、VAAPI、NVDEC/NVENC、Rockchip MPP、V4L2 M2M、VideoToolbox 按实际硬件探测。软件编码与原画保留，参数测试不冒充真机实码验收。
- 多节点集中管理、批量配置、租户隔离和签名模板通过受限 API。节点离线不能拖垮视频核心。
- 离线安装/恢复、升级前容量校验、schema 迁移、配置 diff/dry-run、版本锁、签名更新、健康检查回滚和 SBOM。
- `prototype/freertos/` 已有无堆分配 C11 PS/RTP 分片原型和主机测试。它只处理调用方提供的 PS span 并对多 RTP 目标分片，不是完整 FreeRTOS 网关；板端 RTOS/摄像机 SDK/GB28181 会话及RAM、吞吐、温升仍待实机验证。

## 架构主动发现

以下是完整对话中提出、用户确认需要记录的探索项。它们仍需收益、成本、依赖、风险、资源影响、阶段和验证，不自动等同于已实现。

| 分类 | 方向 | 收益与代价 | 验收路径 |
| --- | --- | --- | --- |
| 可靠性 | 分段健康分、自愈重连、watchdog、崩溃恢复、优雅关停、时钟漂移、断流安全占位、故障演练、跨重启索引 | 限制故障影响面；自动行为需退避、审计和优先级，历史需容量 | fake fault、时序回放、实际连接/资源释放 |
| 安全治理 | TLS/轮换、RBAC、只读账号、脚本沙箱、API版本/限流/幂等、秘密轮换、加密备份、脱敏包、签名升级、SBOM | 保护远程配置和供应链；增加密钥/权限生命周期及恢复复杂度 | 未认证、跨站、权限、脱敏、更新回滚与包扫描 |
| 兼容性 | 目标能力协商、profile矩阵、schema迁移、diff、版本锁和回滚 | 减少不兼容输出；转码可能形成更多编码成本 | fake peer、浏览器和真实接收器矩阵 |
| 运维与数据 | 事件时间线、IDR索引、回放、保留/删除、租户隔离、Webhook retry/dedup、模板签名 | 支持事故复盘和多节点；需有界存储和删除治理 | 磁盘满、重放、重复事件、迁移和跨租户测试 |
| Web | 多语言、无障碍、键盘/移动触控、拓扑、主题/品牌、脱敏分享 | 提升现场使用；复杂画布会占浏览器资源 | 浏览器 DOM、移动视口、焦点、对比度和页面性能 |
| 性能功耗 | 模式预算、按目标准入、闲置降采样、温升/降频与无忙等调度 | 保障长时出流；温度/功耗需要可测真机 | ARM/ARMv7 与多平台长时帧间隔和功耗测试 |
| 测试生态 | 模糊、回放、虚拟源、fake 协议、视觉样本和性能门槛 | 提前发现边界回归；样本和耗时有维护成本 | 可重复、有限时、版本可追溯的 CI |

## 性能预算记录要求

每个新模块评审说明常驻成本、每路/每目标成本、峰值、空闲回收、降级策略和测试证据。缺实际数值时标待测，不能用设计估算冒充测试。

| 分层 | 数据项 |
| --- | --- |
| 冷启动与空闲 | CPU、工作集/PrivateBytes、Go heap、runtime sys、GC、goroutine、句柄/线程/socket、启动和回收 |
| 单路 RTSP 原画 | 增量 CPU/RSS/网络、输入/输出 FPS、首帧、最大帧间隔、缓冲和重连 |
| 每个 GB/RTSP/SRT/WHIP 目标 | 目标成本、复用比例、队列字节/帧数/年龄、带宽、隔离与接收端解码 |
| Web 预览 | 服务端和浏览器资源、变化帧、取消/重连、最大停顿和订阅释放 |
| 每个滤镜编码器 | CPU、RSS/PrivateBytes、heap、共享目标数、关键帧等待、同步和空闲释放 |
| 拼接、虚拟通道、回放、录像 | 像素率、tile/通道数、缓存字节、同步误差、磁盘、编码和释放 |
| 长时和热负载 | 30–60 分钟或足够暴露趋势的样本、峰值/回落、温升/降频/功耗和连接总量 |

## 构建、文档和现场交付

| 平台 | 架构 | 发行组合 |
| --- | --- | --- |
| Linux | amd64、arm64、ARMv7 | Standard、Lite-Web、Lite |
| Windows | amd64 | Standard、Lite-Web、Lite |
| macOS | amd64、arm64 | Standard、Lite-Web、Lite |

GitHub Actions 需测试、跨架构构建和校验。发行包携示例配置、中文快速上手/部署/升级说明、许可证与校验和，不含任何凭据。针对本轮变更重建包，不能引用旧版本作为证据。

中文文档覆盖快速上手、配置、平台部署、自启动、升级恢复、单路输入与 PS/AU 共享扇出、协议音轨限制、滤镜素材、低配调优和排障。授权 Windows 现场交付 Standard、Web、自启动和保存后状态，访问地址与临时码通过受控渠道，不写入仓库。Ubuntu 保留用户当前部署边界。Git push 暂时失败不阻塞本地工作。当前源码已重建 v0.7.6-dev 的 18 个无 CGO 包到 `/tmp/streambridge-packages-final6`，SHA256SUMS、归档完整性和凭据扫描通过。Windows 现场仍是先前可核验的 v0.7.3-dev，当前主机不可达，因此不能把 v0.7.6-dev 描述为已部署。平台点播和浏览器解码仍待验证。

## 当前快照

| 领域 | 源码 | 本机/浏览器 | 包/部署/现场 |
| --- | --- | --- | --- |
| 核心 RTSP/GB/SIP/PS | 有实现和持续修改，协议与 app 文档列有 fake/race/资源测试 | 测试记录以 verification.md 为准 | Windows v0.7.3-dev 已部署，source streaming、target-119 registered 和 health score 100 已核验；不能据此推断真实平台点播 |
| H.264/H.265/G.711/SRT/WHIP | 能力和文案覆盖主要组合 | fake peer 覆盖见协议矩阵和测试记录 | 真实平台、浏览器、SRT 接收端和 WHIP/NAT 待测 |
| LAN Web 预览 | MJPEG 和 WebCodecs 路径存在 | 有 Playwright smoke 记录 | v0.7.3-dev 已部署，页面/认证/工作流/健康 API 可达，现场最终解码待观测 |
| 滤镜/热更新/Director | 有层编辑、热更新、alert、calendar schedule、全幅图片/视频、关键帧及数字视角面板 | config/app/filter race、视觉解码和 Chrome smoke 覆盖日期场景、裁剪预置位与巡航；视频测试证明运动素材、EOF恢复与 mask；关键帧 worker重启相位从0重新开始 | v0.7.3-dev 已部署，现场未触发滤镜/Director 输出。现场旧Director版本不代表新特性 | 视频图层 UI smoke、素材插播过程资源长测、完整时间轴手势、独立 per-output 数字视角库、平台互操作仍待补 |
| 拼接音轨 | `audio_source` 选择一路 8 kHz mono G.711 A/U；未设则静音，不混音 | `TestLiveMixedGrid`、默认静音、音频PTS基准、PS同步、重连恢复、缓冲所有权和乱序丢弃测试 | 最新源码未部署现场。fake mux/reader 不证明接收端音画互操作 | 真实 GB/RTP 与 RTSP 客户端音画、音频断流和长期同步待验证 |
| 媒体资产目录 | Standard认证list/probe/content/import/delete接口已实现，删除保护磁盘和运行配置引用 | PNG/JPEG/TXT/JSON/字体、MP4/MKV/TS、symlink/path、ffprobe限额、stdout cap、HTTP auth/origin/content/import/delete通过；重复预览取消128轮回收订阅与worker通过 | 新包已重建但未部署、未现场验证。可浏览器本地预览已导入视频，但不能视频插入网关场景/播放，无素材版本恢复 | Windows ffprobe可用性和峰值资源，普通用户现场素材UI运行链路 |
| 日历定时 | `include_dates`/`exclude_dates` 可与星期并集/排除，日期仅模式、跨午夜开始日语义和 IANA DST 已实现 | config/app race 覆盖无效/重复/冲突日期、跨午夜、Spring gap/Fall repeat；Chrome schedule 表单通过 | 最新包待重建；真实节假日/系统时区和现场注册周期尚待测 | 日期计划持久化与数据库日历同步无接口，复杂补执行策略待定义和测试 |
| 拼接音轨选择 | `composite.audio_source` 选一路 G.711 A/U，不选则静音，无混音；视频保持 H.264 xstack | mux/PS 单测覆盖共同时间基准、PTS 对齐、payload 复制所有权、乱序丢弃、丢包不影响视频、重连恢复 | 最新包待重建；真实 GB/RTSP 接收端音画互操作待验证 | 选定来源不是音视频硬同步 clock-servo，没有混音和不同声道/采样率输出 |
| 数字视角与巡航 | 工作台复用 crop DirectorScene 作为数字预置，set/return base，5–3600 秒页面生命周期巡航 | 独立与集成 Chrome smoke 覆盖无 crop/未分配禁用、切换/停止、导航重开同 ID 取消、lock best-effort cancel、移动视口 | 最新包待重建；只改 DirectorScene 时仍对同一 source/filter 绑定的所有输出共同生效 | 无独立变换库、持久巡航、截图位或时间偏移；物理 ONVIF 完全分离 |
| 变量 | 有界store、editor API和Web页面已经整合 | automation/editor full/race与Chrome fake API smoke覆盖CAS、int64、TTL/容量、XSS文本和锁定取消 | 已部署，现场未执行操作 | YAML/API/automation统一入口、事件监听、持久化和多principal权限 |
| 主题与Logo | schema、品牌色/名称/主题编辑和图片读取源码已整合 | desktop/mobile editor smoke覆盖品牌名称/色/主题保存与重载；assets API测试覆盖图片响应 | 已部署，现场未执行品牌操作。尚未使用现场品牌Logo | 多浏览器对比度、品牌图片和主题/系统变化 |
| PTS、停帧和 Windows RSS | 状态页标签区分扩展视频 PTS 与连接时长，并说明 RTP 低32位回绕 | 状态/时间戳源码和本机 wrap tests存在；窗口和 GB dialog 面板另显示线路低32位值 | 长时现场回绕、帧停顿与 PrivateBytes/RSS 趋势尚未核实 |
| Actions 和交付包 | CI 和打包脚本覆盖六平台 Standard/Lite-Web/Lite | v0.7.6-dev 当前源码构建 18 个无 CGO 包，`SHA256SUMS`、tar/zip 完整性和归档文本凭据扫描通过 | Windows Standard 现场仍是已核验的 v0.7.3-dev，v0.7.6-dev 未部署，目标主机当前不可达。GitHub Actions workflow 本轮尚未在线执行 |
| 工业、工作流、AI、FreeRTOS、多节点 | 有需求及部分独立方向，需按模块证明 | 不以讨论或旧摘要标成当前集成完成 | 单项状态未证实 |

素材 API 的本机结果覆盖有界导入、目录/元数据、图片读取、单 Range 视频读取和有引用保护的删除。Chrome smoke 已对本地合成 H.264 MP4 解码首帧并确认退出编辑器会释放播放器；这仍不能证明网关场景视频播放、音轨混合或真实输出接收端支持。

## 每阶段结束

1. 按本文件、场景专项、协议矩阵和测试记录逐项核对状态。
2. 运行相关 Standard、race、Lite、Lite-Web、浏览器和跨架构检查，并检查 git diff --check。
3. 抽查安装包无凭据，配置示例使用安全占位符。
4. 媒体持续变化、最长停顿、连接回收、隐私遮罩及资源趋势没有证据时继续标待验证。
5. 写清下一项可执行工作并继续推进，不以完成单一模块结束全清单。
