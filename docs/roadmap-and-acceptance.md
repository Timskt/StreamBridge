# StreamBridge 持续路线与验收清单

本文件保存用户与侧聊助手完整讨论形成的目标、设计方向、工程护栏和当前验收状态。状态快照日期为 2026-12-27。阶段划分用于持续开发，不表示已完成项可以跳过，也不把外部依赖阻塞当作停工理由。最终源码 Standard 与 Standard race 各 910 项、Lite race 646 项、Lite-Web race 648 项通过，均为 28 包；`go vet -p 1 ./...`、嵌入 JavaScript 语法和 `git diff --check` 通过。editor、director、digital-view、variables、workflow smoke 和本机 Gateway/FFmpeg/Chromium/fake RTSP 集成通过。最终源码构建的 18 个 Standard/Lite-Web/Lite 归档已通过 SHA-256、完整性、必需文件和秘密特征检查，包位置见 [最终复验](verification.md)。Windows 现场 2026-12-27 12:56 UTC 只读复核显示 TCP 22/18080 可连接、工作台登录页返回 200、未认证状态/health API 均返回 401；SSH key 认证失败且无 agent identity，未部署当前包、未登录或修改现场。最近历史核实版仍为 v0.8.2-dev，当前现场版本待通过安全凭据渠道重新核验。ARM/macOS 实机、Windows 最新包部署、真实 GB 接收端连续解码和全量扩展功能仍有清单中明确的缺口，不把 fake 结果、包构建或历史现场记录标为当前现场完成。素材目录认证删除入口拒绝仍被磁盘或运行配置引用的文件。历史 ring buffer、source history 配置、脱敏帧索引 API、有界 Workflow 核心、临时滤镜预览、历史偏移预览、动态图片变换、裁剪平移、主备回切、动画 PTS 相位连续、默认队列预算、池化 AU fanout、滤镜模板和 loopback RTSP test-source 已有源码路径。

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
- 视频 AU 最大值为 8 MiB，RTSP 分片累计有预解码边界。超限 AU 在输入、fanout 与 PS muxer 入口拒绝，并等待可解码随机访问帧恢复。超过队列预算的随机访问帧有独立保留与诊断策略。
- 音频尽可能直通。音频丢包不触发视频关键帧等待。视频丢包按 SSRC 和序号缺口处理。
- 编码、复杂滤镜、拼接、录像、AI、脚本、拓扑动画和诊断历史按需启用。空闲时关闭订阅、定时器、socket、worker、编码器和子进程。
- 资源不足时优先保护核心 GB/RTSP 输出和隐私遮罩，再降低低优先级预览、分析和动画。拒绝或降级时显示原因。
- 每个平台持续记录 CPU、RSS/PrivateBytes、Go live heap、runtime sys、GC、goroutine、句柄、线程、socket、网络缓冲、首帧、延迟、停顿、吞吐和长期增长。区分 FFmpeg 子进程和浏览器内存，不能用单次 RSS 判断泄漏。

## P0 直播正确性与现场回归

| 工作项 | 当前状态 | 验收内容与边界 |
| --- | --- | --- |
| 局域网 HTTP Web 预览 | v0.8.1-dev 在 Windows 0.0.0.0:18080 监听。登录、认证 API、HTTP 兼容预览与取消均已现场检查 | 实际 H.264 3840×2160 摄像机通过 LAN HTTP 工作台预览 128 帧，15 秒内 68 次采样像素变化，最大浏览器间隔 457 ms；停止后预览请求终止、FFmpeg 子进程为 0、会话数回到 0，390 px 无横向溢出 | 外部平台浏览器播放仍未观测，嵌入式 WebView 和 HEVC 接收端仍待验证 |
| 工作台登录防暴力尝试 | 来源限速、固定容量失败记录与周期清理已实现 | editor Standard/race tests 覆盖阈值、冷却、到期、容量、成功登录重置与并发；本轮现场固定登录文件认证请求成功 | 登录文件仍保存在 D 盘受限目录，未回显或写入包；新版本服务重启后登录成功 |
| 播放中热更新 | 有 app/filter 更新路径和部分图层、遮罩像素测试 | 逐项测滤镜参数、图层、模板绑定、场景、来源和输出配置。记录会话、SSRC/序号、PTS/DTS、音画偏移、关键帧等待和最长停顿。需重协商时明确原因 |
| 首帧后卡住、回跳和随机 GOP 入会 | 曾经针对 4K H.265 排查，摄像机后已切回 H.264；当前 Windows v0.8.2-dev 输入 H.264 3840×2160、25 fps | LAN HTTP Chrome 连续变化帧和取消回收已验。4 次已结束 GB sender 调用 ACK 至首帧 522–2456 ms，每次写出 188–205 帧，最大写出间隔约 2.1 s，接收端解码未知 | 1080p 真实摄像机经过 denoise/dehaze/eq/text 本机滤镜 20 秒输出 500 帧、25.67 fps。4K 部署 filter-1 约 5–7 fps，存在源分辨率相关降速线索；需接收端解封装/解码证据确认无法播放环节 |
| RTP 丢包恢复 | 有按 SSRC/序号缺口处理的代码和回归 | 注入 G.711 丢包和视频丢包。音频丢包不触发视频关键帧等待，视频丢包后用携带 SPS/PPS 或 VPS/SPS/PPS 的随机访问帧恢复 |
| 背压和关键帧预算 | 默认每目标队列 2048 KiB / 500 ms / 64 帧，AU 上限 8 MiB；每队列只额外保留一个达预算随机访问帧，普通预测帧不获额外预算；超限 AU 在分片累计和解码后两处拒绝，并等待随机访问帧恢复 | 精确预算/单个额外 IDR/预测帧/最大 AU/fanout recovery tests，队列 race 连续 10 轮；最终 `BenchmarkBoundedAccessUnitFanout` 为 0 allocs/op、287–298 ns/op | 真实设备无队列告警的旧版本样本 | 延迟 ACK、4K VBR 突发、大 IDR、超限拒绝和恢复的现场趋势 |
| 主备 RTSP 切换 | fake RTSP 覆盖主路故障切备用、主路恢复的 DESCRIBE 探测、回切随机访问/Discontinuity、`using_backup`、探测尝试/失败/最近成功状态与 PS/状态 PTS 单调。探测每 30 秒默认一次，只发 DESCRIBE，不建立第二路 PLAY | `go test -race -count=5 -run '^TestRTSPSource(ReturnsToRecoveredPrimary|FailsOverDuringPlaybackWithoutResettingTimeline|SwitchesToConfiguredBackup)$' ./internal/source` 通过。配置默认/上限、工作台编辑和状态卡片已实现 | 主路 DESCRIBE 恢复但 PLAY/视频失败后的现场切换、分辨率变化遮罩/编码和真实相机仍需单独验证 |
| 高低负载媒体样本 | 本机已有 H.264/H.265、随机 GOP、弱网、重连及实际解码路径。合成 H.265 Main10 4K 输入转码 H.264 720p25 通过 4 秒连续性验收 | `TestMain10Live`：合成输入 14.01 Mbit/s、最大 AU 174 KiB；输出 97/100 帧（2.68 Mbit/s）、G.711U 193/200 包；首帧 159 ms、最大帧间隔 104 ms、延迟 256 ms、最大 A/V PTS 差 60 ms、97 个输出帧哈希不同 | 同一摄像机输入/平台接收端证据待现场。缺低帧率长 GOP、4K 高码率 VBR 突发、分辨率切换与 B 帧的同版本统一 soak、弱网停帧上限与外部解码结果 |
| Windows 资源回归 | v0.8.1-dev 现场空闲趋势采样完成 31 个点、30 分钟、0 次采样错误 | 旧版 WorkingSet/PrivateBytes/heap/runtime/handles/goroutine 见现场样本；另有最终源码后 Linux fake SIP/RTP 30 分钟、36,000 通 soak，运行峰值 heap 5,275 KiB、runtime sys 29,142 KiB、RSS 26,752 KiB、handles 10、goroutines 6，timer settle 后 heap 1,264 KiB，关停后 heap 1,233 KiB/handles 9/goroutines 2/fd 10→10 | 新版 Windows 组合预览/点播/滤镜 soak 尚未执行。Linux fake media 不代表 Windows/摄像机；各内存值不可相加 |
| Windows 自动回滚路径匹配 | 代码已规范化 SCM 二进制路径大小写、斜杠及设备前缀，Windows 文件系统路径测试在本机 OS-independent cases 覆盖 | 全量 race 与 Windows amd64 交叉编译 | 本轮更新采用保留旧二进制的原子文件替换并核新版本，自启动任务保持启用 | GitHub Windows runner 的 OS-specific updater service test 仍待 Actions 执行 |
| 点播黑匣子 | 状态、日志和诊断已有部分能力 | 每次点播按 INVITE、SDP、ACK、等待 IDR、首帧写出、持续输出和回收计时，标明接收端解码不可由发送端观测。低频冻结检测与环形历史必须有界并脱敏 |
| 浏览器完整播放 | 现场 v0.8.2-dev 接收过 4 个已 ACK GB 会话，每个 sender 持续写出；发送端 external_decode 为 unknown | LAN 工作台在 Chrome 138 解码真实 H.264 摄像机的兼容预览，15 秒 130 帧且持续变化；不是平台 FLV 接收端 | 先前提供的外部页面地址未取得当前有效播放证据。真实平台再封装和浏览器持续渲染仍待现场可用地址及可观测接收端 |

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
| 模板与分配 | 有 12 个内置用途预设，覆盖清晰增强、色彩、画面方向、水印、动态数据、隐私遮挡、低码率；预设只创建草稿副本，不自动改目标 | 真实 DOM smoke 逐一核对五个新增模板选择、详细说明和不修改现有配置；底层 filter visual 覆盖 sharpen/denoise/dehaze/eq/hflip/image 等实际像素 | 模板资源估算仍是相对开销说明；模板版本/兼容接收端自动分析和多目标批量分配仍需继续 |
| 视觉回归 | 有真实编码/解码 filter visual 测试 | 固定图/运动视频覆盖枚举，测试选择、编辑、保存、热更新、预览、像素、隐私保护、恢复和 CI |

素材 catalog 源码测试覆盖 PNG/JPEG/TXT/JSON/字体、MP4/MKV/TS、路径/symlink、ffprobe限额、原子导入、重复文件不覆盖、中断清理、单Range/HEAD/多Range拒绝和并发读取。单文件上限按图片8 MiB、视频256 MiB、文本/JSON 1 KiB、字体8 MiB，目录1 GiB/128项、导入1并发、视频读取2并发。FFmpeg 子进程没有跨操作系统硬RSS限制，仍需 Windows ffprobe 实机资源测试。工作台视频预览限定单次64 MiB并受认证、Host/Origin与CSP保护。当前窗口 Standard 包/安装更新状态见下方现场表。

### 专业工作台与场景视觉

- 盘点全站页面并统一品牌、颜色、字体、栅格、间距、信息层级、图标、动效、加载/空/错状态。
- 首页可视拓扑从源、RTSP 输入、原画/滤镜分支到各目标，显示码率、FPS、延迟和错误。拓扑绘制与动画由浏览器承担。
- 预览、右侧属性面板、底部可排序图层栏组成工作区。滤镜模板库支持效果预览和原画对照。
- 编辑文字、图层、颜色、透明度、遮罩、裁剪和模板参数时，工作区必须同时显示该来源的连续原画和当前草稿效果。效果预览应走与目标输出相同的滤镜图和编码参数，配置变化在编辑预览中快速刷新；草稿只作用于预览，只有点击「应用配置」后才改变正式目标。提供同一时间点的并排对照、滑动对照和静态参考图对照，并明确标注帧时间、输入源、草稿/已应用状态及浏览器解码限制。用户切换模板或目标时保持原画可见，不因编辑动作重连正式 GB Dialog、RTP 或 RTSP 输出。
- 预览与正式分支共享源拉流、解码素材和可复用处理资源。预览订阅、待处理草稿和独立编码任务有明确并发与内存上限，离开页面或锁定时取消并回收；资源不足时暂停或拒绝编辑预览并说明原因，不影响正式输出和隐私遮罩。预览不得用静态绘图冒充处理后的视频帧，静态参考图只用于用户显式选择的静态对照。
- 场景画布支持拖动、缩放、吸附、多选、分组、锁定、隐藏、复制和撤销/重做。文字、时钟、图片与裁剪层的关键帧轨道共用每个 rendition 的扩展媒体 PTS 起点，可设 0–3600 秒相对延迟、循环和四类缓动。FFmpeg worker 重启与输入 Discontinuity 恢复保持相位，场景/关键帧配置更换和输出空闲后的新会话会重置。文字/时钟/图片支持位置/透明度，图片另支持有界缩放/旋转，裁剪层可在固定尺寸内平移。一个滤镜 variant 只保留一个小型 PTS 原点/锁状态，不增加每帧 allocation、goroutine、timer 或 FFmpeg worker；图片缩放/旋转在已有滤镜 worker 内逐帧处理并限制临时图像大小。
- 浏览器交互热点与烧录视频图层分开。Director 场景可配置不超过 16 个带名称、百分比位置和尺寸的网页热点，仅显示在工作台实时预览层。可切换已配置场景或向已配置工作流节点发有界认证事件。禁止任意 URL、脚本、ONVIF PTZ 或其他未授权动作。
- 主题、Logo、产品名由配置/Web/API 共用 schema；切换品牌不重连媒体。Logo 图片通过认证同源接口读取。
- 桌面和移动浏览器验证密度、触控、键盘、焦点、对比度、错误反馈和页面开销。
- 实时编辑预览验收逐项观察参数连续变化、文字中文与时钟变化、图层顺序、图片透明、隐私遮罩、几何/颜色效果、模板切换、输入分辨率变化和取消/恢复。使用同一帧或可关联的连续帧做原画对照，确认效果预览真实解码、正式目标在未应用前保持旧效果、应用后输出按关键帧切换且音画时间戳连续。记录预览启动耗时、最大刷新间隔、卡顿、CPU/RSS/Go heap、FFmpeg 进程、会话数和离页释放。

## 自动化、变量与外部数据

| 能力 | 当前状态 | 验收合同 |
| --- | --- | --- |
| 统一配置与运行时入口 | 主媒体配置由 YAML/API/Web 共用 config schema；Workflow DAG 通过同源 Web/API 配置并单独持久化，尚不嵌入主 YAML | 有界节点/载荷/历史、去重、防抖、cooldown、重试、上下文时限和并发上限通过 automation/editor 测试；版本化 DAG、白名单脚本、周期/日历/告警及回放有 Chrome workflow-smoke |
| 变量中心与动态图层 | 有界 store、editor API/Web 已实现，web namespace 的 JSON text layer 可声明 data.variable: web:key，set/CAS/increment/delete同步更新文件；服务期间单个有界轮询器检测TTL到期并清空陈旧值 | automation/editor tests覆盖CAS、int64精度、TTL/容量/XSS；Chrome smoke覆盖变量操作及桌面/移动工作流编排。Standard 可选择通过 STREAMBRIDGE_PERSIST_VARIABLES=1 原子快照持久化，恢复绝对 TTL 与修订号，启动时刷新绑定素材并清除已过期残留；测试覆盖精确大整数、重启、过期、保存失败不改运行态、关闭时不落盘及 watcher 到期释放。仍为单 namespace、单绑定变量固定 value，暂无多 namespace 入口、事件订阅及外部来源统一性 |
| 外部数据 | 网关支持 MQTT/Webhook/有界 HTTP JSON workflow，最多 8 个 MQTT 客户端。可选 Python 工具支持 Modbus TCP/RTU、串口 JSON、Linux SocketCAN、OPC UA 匿名/证书会话、RabbitMQ/WebSocket relay 和受控 HTTP 模型 | fake server 与真实临时网关集成覆盖变量/图动作、RabbitMQ 确认、WebSocket 投递、OPC UA 证书与动态框像素 | 外置适配器依赖独立 Python 环境和 JSON 配置，尚无网关内统一连接管理/RBAC。工业真设备和正式 AI 模型待外部验证 |
| 规则与脚本 | 有界 DSL 节点、动作 allowlist、版本/回放、单步调试，Workflow retry/debounce/dedup/cooldown/并发上限已实现 | Standard/race editor/automation tests 与 1366/390 px 浏览器联调 | 通用语言进程沙箱、WASM/cgroup 资源限额和 RBAC 审计仍待实现 |
| 临时上下文 | 有变量 store 可复用 | TTL、字节、namespace/租户隔离，区分短期内存和可选持久化 |
| 日历和任务 | 目标、滤镜、Director schedule 增加 include/exclude ISO 当地日期，weekly/date union、date-only、exclude veto、overnight start-date 和 DST 语义已实现 | config/app race tests 覆盖有效/无效/重复/冲突日期、跨午夜与 America/New_York 跳时/重复时段；Chrome Director smoke 覆盖日期字段写入 | `docs/calendar-schedule.md`；具体连接器调度错过执行补偿、时区数据库版本影响和现场节假日日历仍待运行时场景验收 |
| 可视化工作流 | 有界 DAG、白名单 DSL、模拟/隔离回放、单节点调试、版本、暂停恢复、HTTP/周期/日历/告警触发已实现 | Standard editor/race 与本机网关 Chromium 覆盖连线、脚本、变量实际写入、历史恢复、HTTP 防抖、回放隔离、周期变量变化和退出回收 | YAML 内嵌、多租户角色、跨图调用及通用进程沙箱未实现。RabbitMQ/WebSocket 是单独的外置 adapter |
| 方案包 | config/filter import/export 不等于完整业务包 | 脱敏包含布局、滤镜、素材、变量、规则、工作流、录像与主题，并检验版本、签名、兼容和回滚 |

脚本或协议 adapter 不得在视频每帧路径执行。核心 GB/RTSP 不得受脚本、AI 或工业网关拖垮。

外部连接管理与业务上下文继续保留完整对话细节。多个 MQTT broker 和 RabbitMQ/HTTP/WebSocket 使用独立连接 ID、TLS/认证、客户端 ID、心跳、超时、自动重连、并发上限、有界队列、重试/离线缓存和收发/错误状态。消息处理遵循 MQTT QoS、RabbitMQ publisher confirm 与 consumer acknowledgement、HTTP 幂等键、指数退避、过期和死信策略。每个 destination 单独报告投递结果。

脚本工作室要求受限语法高亮、中文补全/API 帮助、代码模板、错误定位、热更新、版本与回滚、按业务 API 的权限调用、模拟输入和解释执行路径。优先事件驱动与预编译。具体语言、浏览器编辑器依赖和预算须基准比较后确定，不把提案中的单次时间或并发数固定成不可修改要求。

上下文按全局、租户/项目、设备、业务流程、单次任务和脚本隔离。支持具容量的字符串/数值/布尔/JSON，计数器、列表、集合、有界队列、ring buffer 和时间窗口。共享更新采用 revision/CAS 或原子计数，暴露 TTL、剩余时长、来源、权限、可选持久化、历史/变更通知和总空间。跨多个 MQTT、RabbitMQ 与 HTTP 调用的数据应有业务实例 ID、过期策略和清理。临时图片/二进制另走受控文件存储，不直接混进无界变量。

可视化工作流目标包括节点级模拟输入、查看中间值/路径、单节点运行、暂停/恢复、重试、消息去重、防抖/限频、执行时间分位、错误、事件历史、隔离回放与版本恢复。条件模板要有滞回和清晰的恢复语义。运行时动作包括文字/滤镜/场景/目标启停、截图、录像、消息与 Webhook，但每种动作都继承权限、容量和会话影响说明。

## P2 场景编排与复合媒体

历史索引、PS 导出和关键帧对齐的 10 秒浏览器预览支持受限 offset_seconds 时间窗口。工作台可选最近、5、10、30、60 秒偏移。WebCodecs 使用有界帧记录，HTTP LAN 使用有界 FFmpeg/MJPEG 回退。现场设备和浏览器解码仍待核验。

详细状态由[场景导演文档](scene-director.md)维护。导演工作区现已提供全场景动画轨道总览，按同一媒体时间显示图层、各自 offset、循环关键帧和合并时长，轨道选择会聚焦相应图层，属性输入即时刷新总览。浏览器 smoke 已覆盖两条不同延迟的轨道、共享播放头和 390 px 视口。当前仍是编辑器总览与单轨近似预览，完整合成帧预览、轨道曲线和实际输出持续播放需要单独验收。持续验收至少包括：

- 常驻场景、临时插播结束恢复、带 TTL 图层及断流/告警场景。
- 优先级、冷却、防抖、延时、持续期、取消、续期与确定恢复目标。
- 声明式动画时间线，输出相对坐标和单调时钟，控制位置、缩放、裁剪、旋转、透明度、缓动、循环与过渡。
- 预览与属性面板、素材库和校验、场景复制、多轨图层时间线、目标分配、资源提示、原画对照、草稿、dry-run、模拟、应用和撤销恢复。
- 时间轴需有播放、暂停、逐帧、实时预览和曲线控制。画布对象支持多选、吸附、对齐和锁定。视频素材与图片素材只从校验过的受控目录使用，检查格式、尺寸、时长、FPS、码率和资源成本。音频明确选择摄像机、静音、素材音轨或混音。
- 状态显示待应用、运行中、等待关键帧、冲突、资源不足、插播剩余时间和恢复目标。
- 向导与专家模式已接入源码和 fake Chrome smoke。向导按常用目的创建草稿，视频从受控目录 probe 后选择；完整模板库资源成本估算仍缺。普通场景不调用物理 ONVIF PTZ。
- 同 source 可被多次引用到合成画面，每个 tile 独立裁剪/缩放/旋转/镜像/滤镜，同源素材共享。源级虚拟通道支持 `source#channel` 订阅同一 RTSP Fanout 的有界 crop variant、独立 ID/区域/输出尺寸/filter、RTSP 输出、独立 GB Binding 和 Catalog/INVITE、主来源注册共享多通道 Catalog、录像和 status/API 运行状态。新增/移除通道及录像启停可热应用，活动录像参数变化需要重启。虚拟通道 RBAC、该面板直接选择虚拟通道和真实接收端验证仍待完成。
- 同源当前与历史时间点通过有界内存访问单元 ring buffer 提供事故上下文。history 配置按时间/字节/帧数限额，认证索引和 PS 导出可用 offset_seconds 选择 0–3600 秒以前的 10 秒窗口，工作台提供最近、5、10、30、60 秒偏移。另有关键帧对齐的 WebCodecs 帧记录与 HTTP MJPEG 回退，本机 range、鉴权、上限和 EOF 路径已验证。它不是 GB 平台点播，现场解码仍待核验。高分辨率源可拆虚拟通道，各自可输出、录像、绑定 filter 和 GB Catalog；工作台可选择 `source#channel` 虚拟通道并在其独立 Director rendition 上操作数字视角。顶层 GB/RTSP/SRT/WHIP 输出可在工作台复制并单独绑定数字视角滤镜分支。独立权限、数字视角 schema/资源库和跨重启巡航仍待实现，并与实体 PTZ 隔离。
- 支持主备摄像机自动切换，并验证回切、关键帧、输出时序与遮罩保护。

场景 schema/API/仲裁、在播热更新、临时处理预览和部分 layer UI 有本机证据。Standard 全画幅受控视频层通过 FFmpeg 解码验证素材替换、PTS 连续、EOF 恢复、后置遮罩、素材 G.711 音轨和混音。图层多选、分组、批量显隐/锁定、组内拖动、位置撤销重做和 500 ms 轨道偏移已通过 Chrome smoke。网页交互热点与视频图层分离，场景切换和工作流节点触发均通过状态化假 API smoke。编码 worker 重启期间的动画相位现有 FFmpeg 实际像素验收；跨层联合曲线控制、完整模板库成本估算、专项资源预算和真实现场播放仍需分别追踪。

### 测试源和资源总览

- Standard test-source 提供 Bearer MJPEG、motion/colorbars/grid/calibration/gradient/timecode、帧序号与时间码头和有界图片/视频循环。测试覆盖认证、图案像素、时间码回绕、帧/缓存上限和本地视频解码。另有 loopback H.264 RTSP/TCP `/test/live`。`/telemetry.json` 返回受认证的采样帧计数，workflow 输入可驱动模拟业务字段 |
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

GitHub Actions 需测试、跨架构构建和校验。发行包携示例配置、中文快速上手/部署/升级说明、许可证、CycloneDX 1.5 模块 SBOM 与校验和，不含任何凭据。SBOM 由每个 edition/OS/架构实际构建的 `go list -deps` 生成，Lite 与 Lite-Web 依赖集合分开。打包脚本自动核对 SBOM 引用、归档路径、必需文件、秘密特征和 SHA-256。本机 18 个归档已通过该流程，模块计数以具体 GOOS/GOARCH 为准。发布签名仍待配置 GitHub 可信发布身份与签名策略。针对本轮变更重建包，不能引用旧版本作为证据。

中文文档覆盖快速上手、配置、平台部署、自启动、升级恢复、单路输入与 PS/AU 共享扇出、协议音轨限制、滤镜素材、低配调优和排障。Windows Standard 已更新至 v0.8.2-dev，Web 保持全网卡绑定，自启动计划任务 Enabled/Running。Ubuntu 未部署。Git push 与 GitHub Actions 在线执行未进行。Windows 当前认证 Web 地址见本文现场状态，登录凭据未写入报告。

## 当前快照

| 领域 | 源码 | 本机/浏览器 | 包/部署/现场 |
| --- | --- | --- | --- |
| 核心 RTSP/GB/SIP/PS | 当前 Windows Standard v0.8.2-dev，配置保留 H.264 4K 输入和 target-119 | 输入约 25 fps，最近采样约 14.5 Mbit/s，最大输入间隔 161–173 ms、0 丢包；target-119 注册、健康 100。当前无会话。历史观察 4 次 SIP 200/ACK 确认的呼叫并关闭，sender 每次写出 188–205 帧 | external_decode unknown；历史呼叫最大 sender gap 约 2.1 s，检查 4K 滤镜路径及平台接收端 |
| H.264/H.265/G.711/SRT/WHIP | 能力和文案覆盖主要组合 | fake peer 覆盖见协议矩阵和测试记录 | 真实平台、浏览器、SRT 接收端和 WHIP/NAT 待测 |
| LAN Web 预览 | WebCodecs 与 MJPEG fallback 已部署 v0.8.2-dev，监听 0.0.0.0:18080 | 真实 Chrome/HTTP 摄像机预览 130 帧、7 次变化，最大显示间隔 458 ms；一次 request 完成，停止后会话清零、FFmpeg 子进程回收，390 px 文档无溢出 | 实测地址是 http://10.126.126.11:18080/。不等同于平台 FLV 端点解码；Android WebView/真实外部播放器待验证 |
| 滤镜/热更新/Director | 有层编辑、热更新、素材音频、alert、calendar schedule、全幅图片/视频、共享动画轨道、动画 phase continuity、12 个滤镜用途预设、图片 scale/rotation、crop pan 和数字视角面板 | Standard/race 解码验证变换像素与 PTS/DTS；新增 FFmpeg 实际像素验收 encoder 重启后相位连续；Chrome 验证图片变换/裁剪参数、共享轨道和预设草稿；本机 Gateway + 生成 RTSP 源播放通过 | Windows v0.8.2-dev 已部署；本轮最终源码 v0.8.9-dev 已打包未部署。低配硬件/ARM、25 fps 实时性能与平台持续解码仍待测 |
| 拼接音轨 | `audio_source` 选择一路 8 kHz mono G.711 A/U；未设则静音，不混音 | `TestLiveMixedGrid`、默认静音、音频PTS基准、PS同步、重连恢复、缓冲所有权和乱序丢弃测试 | 最新源码未部署现场。fake mux/reader 不证明接收端音画互操作 | 真实 GB/RTP 与 RTSP 客户端音画、音频断流和长期同步待验证 |
| 媒体资产目录 | Standard 认证 list/probe/content/import/delete API 已实现并打入 v0.8.2-dev | PNG/JPEG/TXT/JSON/字体、MP4/MKV/TS、symlink/path、probe限额、Range/HEAD、原子导入和引用保护删除测试通过；Chrome 编辑闭环通过 | 当前包已部署；现场未对素材导入、素材音轨和 Windows ffprobe 单独执行 | Windows FFmpeg 子进程峰值和现场输出素材验收 |
| 日历定时 | `include_dates`/`exclude_dates` 可与星期并集/排除，日期仅模式、跨午夜开始日语义和 IANA DST 已实现 | config/app race 覆盖无效/重复/冲突日期、跨午夜、Spring gap/Fall repeat；Chrome schedule 表单通过 | v0.8.2-dev 已打包并部署；真实节假日/系统时区和现场注册周期尚待测 | 日期计划持久化与数据库日历同步无接口，复杂补执行策略待定义和测试 |
| 数字视角与巡航 | 输出选择器支持独立选择 GB/RTSP/SRT/WHIP 或 `source#channel` 虚拟通道；共享模板复制后只绑定所选目标/通道，调用复用其 DirectorScene crop，支持 5–3600 秒浏览器巡航 | `digital-view-smoke.cjs` 覆盖原画/共享/独立输出、虚拟通道继承和绑定复制、保存/应用门控、`source#channel` 作用域、调用/巡航/停止/取消和移动布局；app tests 覆盖虚拟 branch Director 调用 | v0.8.2-dev 已部署，现场未调用；当前源码未部署 | 独立数字视角 schema/资源库、持久巡航、历史截图/偏移未实现；新增分支另占滤镜资源。物理 ONVIF 完全分离 |
| 变量 | 有界store、editor API和Web页面已经整合 | automation/editor full/race与Chrome fake API smoke覆盖CAS、int64、TTL/容量、XSS文本和锁定取消 | 已部署，现场未执行操作 | YAML/API/automation统一入口、事件监听、持久化和多principal权限 |
| 主题与Logo | schema、品牌名/色/主题和登录页 Logo 编辑源码已打包 | desktop/mobile Playwright smoke 验证上传/选择/预览/保存与重载 | v0.8.2-dev 已部署，工作台含登录页 Logo 和显示名称设置；本次未改品牌配置 | 现场实际新 Logo/浏览器辅助功能验收 |
| PTS、停帧和 Windows RSS | UI 区分扩展视频 PTS 和连接时长并解释 32 位外发回绕；Windows resources 采样生效 | 长期测试、4K GB sender gap 以及无播放时 30 分钟 RSS 趋势已记录 | 真实终端 PTS/解码回跳仍不可由 sender 单独确认；v0.8.2-dev 新趋势待观察 |
| Actions 和交付包 | CI/打包脚本覆盖六平台 Standard/Lite-Web/Lite | 最终源码 18 个无 CGO 包、SHA-256/归档完整性/文件清单/秘密特征扫描和 Linux amd64 三版 `version` 命令通过；详见 [verification.md](verification.md) | Windows Standard v0.8.2-dev；本轮包未部署；GitHub Actions 在线执行/push、ARM/FreeRTOS 实机待验证 |
| 工业、工作流、AI、FreeRTOS、多节点 | 有需求及部分独立方向，需按模块证明 | 不以讨论或旧摘要标成当前集成完成 | 单项状态未证实 |

素材 API 的本机结果覆盖有界导入、目录/元数据、图片读取、单 Range 视频读取和有引用保护的删除。Chrome smoke 已对本地合成 H.264 MP4 解码首帧并确认退出编辑器会释放播放器；这仍不能证明网关场景视频播放、音轨混合或真实输出接收端支持。

## 每阶段结束

1. 按本文件、场景专项、协议矩阵和测试记录逐项核对状态。
2. 运行相关 Standard、race、Lite、Lite-Web、浏览器和跨架构检查，并检查 git diff --check。
3. 抽查安装包无凭据，配置示例使用安全占位符。
4. 媒体持续变化、最长停顿、连接回收、隐私遮罩及资源趋势没有证据时继续标待验证。
5. 写清下一项可执行工作并继续推进，不以完成单一模块结束全清单。
