# 侧聊需求交叉审计

## 工作流逐节点样本模拟（本机）

编排的「模拟执行」可以展开条件值、脚本和滞回输出、动作校验参数与选中的后继，并定位节点属性。使用同一图执行路径校验，步骤值只随本次模拟响应返回，原始 JSON 累计限 16 KiB。定向 Go race 回归覆盖值所有权、限额、空值、失败路径、同源限制与历史隔离。Linux Standard 和本机 Chromium 1366×900、390×844 跑通工作流回归，验证键盘展开、精确大整数、被跳过分支、返回属性焦点及变量无写入。当前证据覆盖源码与本机浏览器。安装包与部署另验。见 [操作和 API](workflows.md#http-事件入口)。

Standard 支持主 YAML 内联 DAG 或独立部署文件、跨图引用已保存脚本及显式共享的单个固定目标动作。工作流可以按检查点补跑窗口内最近一次计划，按图归档执行摘要和定时样本，并跨正常重启隔离回放。两类 128 条窗口分别统计运行结果与未运行原因。工作台按别名读取外置适配器状态。变量中心最多声明 16 个自定义 `user.*` 域，和内置域共用存储配额。启用实例快照后可逐域留存变更历史。已通过本机 Chromium 1366/390 px 重启续读、删除撤权和清理。多租户调度、租户及设备隔离、原生消息接入统一管理及权限细化继续单列。真实业务 broker、设备与模型需各自验收。[工作流操作与验证](workflows.md)

## v0.9.36-dev · 本机完成与待验

| 需求 | 证据 | 待验证 |
| --- | --- | --- |
| 素材库、全屏插播、Logo 和跨编辑器复用 | Chrome 1366 与 390 px 验证上传、视频像素变化、引用定位和删除保护。合成源到浏览器另证实实际插播、结束恢复和遮罩 | Windows 现场只做授权预览，素材变更另验 |
| 出现规则及工作流 | 配置往返、模拟、调度状态、固定规则动作、HTTP 和回环 MQTT，按规则可选保留逐日次数和最近事件，独立网关进程重启已核对 | 独立真实 broker、平台接收端与 Windows 原生私有归档验收 |
| 工作流 Webhook | 固定接收方与级别、HTTP/MQTT 账号独立许可、去重、排队和投递回执已验。本机环回验证签名、重试、关闭回收及撤权后停止补发。Chrome 桌面与手机核对保存、模拟和 HTTP 204 | 真实业务接收方、现场部署和安装包另验 |
| 工作台布局、绑定与协议文案 | 来源、协议输出与网络设置新增响应式验收。虚拟通道 RTSP 发布回读保留秘密引用；WHIP/SRT 能力说明与矩阵一致 | 浏览器和 YAML 逐字段覆盖仍继续补齐 |
| 直播隔离及资源 | 点播对话、慢目标换绑、回环长测、持续像素和弱网测试 | Windows 长时匹配负载、现场 GB 播放与跨平台功耗 |

[本机验收记录](verification.md) · [协议矩阵](protocol-matrix.md) · [资源长测](performance-soak.md)

## v0.9.35-dev · 工作台与自动化

场景、普通与场景图层、拼接画格、变量、工作流节点已有按对象提供的菜单。入口包括更多、右键与 Shift+F10。普通输入保留浏览器菜单。单源拼接支持全景与中心、三个细节、画中画、原画对照、历史偏移和四视角。变量搜索与详情、路径与属性、调试和执行历史已接入。工作流 YAML 支持单图离线交换，运行时使用独立版本库。受控素材目录与浏览器上传共用文件引用。逐模块全配置等价性与现场版本仍需逐项核实。见[验收记录](verification.md)。

## v0.9.34-dev · 点播写入与资源采样

P0 原地停帧已捕获四次现场 TCP 写超时，新增失败帧传输阶段采样。P0 资源监控增加 GC 存活对象、归还堆页和 Windows 私有工作集。预设可手动读取当前源分辨率和帧率，仍可选择手动估算规格。源码、本地回归和现场阶段分别见[验收记录](verification.md)。

## v0.9.30-dev · 场景时间控制点与预览恢复

新增 x1/x2 时间百分比，旧曲线保持原参数化。TestLayerKeyframesRoundTrip、TestAnimatedImagePositionsEaseAndFiniteLoops、TestAnimatedOpacityRendersOnImagesTextAndClocks 覆盖显式零、平坦端点、循环、位置、透明度、PTS/DTS。动画及关键帧定向 race 59 项通过。Chrome director-smoke 通过二维拖动、撤销、保存与 320/390/768 px 布局。首次 320 px 出现过页面溢出，复测通过，预览与曲线网格增加显式最小宽度约束。

本机合成 H.264 RTSP + 网关 + Chromium 的 TestDirectorBrowserAgainstLiveGateway 强制结束已出画的实时 MJPEG 段。调整前单次最大绘制间隔 3101 ms，改后一次重开请求用时 256 ms，恢复期间最大绘制间隔 1302 ms。草稿、遮罩、场景恢复、数字放大检查通过，七次预览请求均关闭。过滤后 RTSP 共 351 个访问单元、340 个不同载荷，最长间隔 839 ms。此测试覆盖解码器退出，源掉线与平台接收端仍须独立验证。Windows v0.9.29-dev 运行 614 秒时 15348 帧、工作集 26.40 MiB、私有 57.79 MiB、堆 5.63 MiB、18 协程、254 句柄。

Standard 和 race 各 25 包、Lite 和 Lite-Web race 各 20 包、vet 通过。最终预览退避调整后另跑编辑器桌面/手机/只读和真实网关本地联调。18 个包审计通过，Windows Standard SHA-256 5a06520c1fcd7ab9e0293bb29f7c0ec889e97a7c84f0f69780178c857de16a99。v0.9.29-dev 运行第 720 秒观察到一个 GB 会话、一个 FFmpeg，网关工作集 27.37 MiB、私有 58.73 MiB、堆 4.09 MiB、24 协程、259 句柄、7 套接字。第 947 秒确认会话与 FFmpeg 均归零，复核空闲后备份并切换至 v0.9.30-dev。运行文件 SHA-256 与包内一致，开机任务运行，监听全部 IPv4，匿名请求 401，目标注册成功。现场 HTTP Chrome 390 / 1366 px 首帧 886 / 1174 ms，绘制 61 / 123 帧，内容变化 60 / 122 次，最大间隔 362 / 290 ms，两个请求均关闭。运行第 72 秒输入 1798 帧、25 fps，工作集 25.84 MiB、私有 57.78 MiB、堆 5.32 MiB、运行时 17.23 MiB、18 协程、251 句柄、19 线程、5 套接字、无 FFmpeg。该窗口未观察到新版 GB 点播。

## v0.9.29-dev · 历史点播与滤镜预设

折叠的点播记录仅创建摘要，展开时创建时间线和队列详情，收起后释放。本机 Chrome 桌面和手机已验证 64 条记录仅有一条初始时间线，键盘展开第二条、收起释放、队列详情刷新保留焦点。预设增加用途和关键词组合筛选，搜索只在浏览器处理。

同一媒体代码在 Linux 运行 TestRepeatedPlayback -playback-soak=90s，UDP/TCP 共 1800 次。每 200 次 GC 后采样，堆起始 717、峰值 5072、等待 SIP 事务到期后 1085 KiB，RSS 14268 / 27008 / 24468 KiB，句柄 10、协程 6 均回到初值，运行时仍保留 32982 KiB。Windows v0.9.28-dev 第 325 秒工作集 26.55 MiB、私有 58.37 MiB、堆 3.13 MiB、250 句柄、18 协程、5 套接字。长时增长仍需复测。

v0.9.28-dev 第 600 秒工作集 26.73 MiB、私有 58.48 MiB、堆 4.89 MiB、18 协程、250 句柄、14999 帧。确认空闲后备份并切换 Windows Standard v0.9.29-dev，SHA-256 edfd55ee4c8fbcadc62102824de2de792e4ae0fc271ba7baf8662add11de67a1，开机任务运行，监听全部 IPv4，匿名 401、目标已注册。现场 HTTP Chrome 手机/桌面宽度首帧 1993 / 330 ms，绘制 61 / 121 帧，变化 60 / 120 次，最长间隔 392 / 535 ms，桌面出现一次慢绘制。请求均关闭，第 67 秒 1673 帧、工作集 25.82 MiB、私有 57.83 MiB、堆 3.96 MiB、18 协程、259 句柄、FFmpeg 归零。现场 GB 接收端待验。

Standard / race 各 25 包，Lite / Lite-Web race 各 20 包和 vet 通过。手机截图发现多行卡片文字越界，修正网格行高后 Chrome 桌面/手机/只读通过，新增边界断言，18 包重建审计通过。

## v0.9.28-dev · 点播期间音视频等待

点播摘要展示视频写出距采样时刻的时间，详情分列音频、视频和在途 TCP 写入。最长帧间隔只统计已写完的相邻帧。每次点播增加两个 int64，复用现有写入时间与状态轮询，无新增定时器。TestPlaybackOngoingVideoGapWithAudio 覆盖视频暂停、音频继续、视频恢复和关闭后冻结计时。接收端播放需独立核对。

Standard 和 race 各 25 包、Lite 和 Lite-Web race 各 20 包、vet、Chrome 桌面/手机/只读、18 包清单与审计通过。Windows Standard 已备份切换，SHA-256 87ceb64846a31ace872945c6353150319d44f6a376902ae32c75887c71fbe042，开机任务运行，全部 IPv4 监听，匿名访问受保护接口返回 401，目标已注册。现场 HTTP Chrome 390 / 1366 px 首帧 355 / 315 ms，绘制 61 / 122 帧，变化 60 / 121 次，最大间隔 389 / 308 ms。关闭后运行第 88 秒，FFmpeg 归零，25 fps、2198 帧，工作集 26.05 MiB、私有 58.47 MiB、堆 3.43 MiB、运行时 17.79 MiB、18 协程、253 句柄、5 套接字。该采样窗口无 GB 会话。

## 正式发行来源证明（工作流）

正式版本标签发布前验证 18 个归档及清单，通过 GitHub Actions 构建来源证明绑定工作流身份。普通构建沿用校验和和 SBOM。已在本机解析 YAML、检查 Bash 语法，用 18 个 v0.9.27-dev 实包运行清单生成与比对，并确认缺包、多包、篡改清单均被拒绝。升级器可用 --require-provenance 在解包前强制验证包来源。TestProvenanceBeforeCandidate 用本地模拟 CLI 与发行接口检查缺少工具、拒绝、成功、标签绑定和失败清理。远端签发及真实 GitHub CLI 验证待验。Windows CI 加入 Webhook 补发与文件锁测试。

## v0.9.27-dev · 告警补发与编码分支

2026-12-29，源码 5fddca5 已推送 main。Windows Standard 已部署，包内及运行文件 SHA256 f4bd36589783858388b62f63203097ea05b06f050a9689783f28e3df65a6044d。开机任务已启用、运行中，旧版有备份，全部 IPv4 监听，匿名请求 401，119 注册，输入从 48 增至 1973 帧。局域网 HTTP Chrome 390px 首帧 1028 ms、62 帧 61 次变化、最长间隔 382 ms，1366px 首帧 1127 ms、121 帧 120 次变化、最长 260 ms。两个请求均已关闭。运行 77 秒 RSS 25.84 MiB、私有 57.80 MiB、堆 4.34 MiB、运行时 21.49 MiB、GC 125 次、18 协程、251 句柄、19 线程、5 套接字、0 FFmpeg。旧版运行 1835 秒 RSS 27.04 MiB、堆 3.18 MiB、252 句柄。新版本长期趋势、真实 GB 接收端播放与音画同步待验。现场未开启补发。

本机 Standard 和 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet、git diff --check、Chrome 桌面/手机/只读通过。18 个安装包通过凭据、校验和、SBOM 和版本审计。本机合成 RTSP 和 Chromium 联调共关闭 7 个请求，过滤后 RTSP 输出 383 帧、378 个不同载荷，最大间隔 844 ms，预览恢复阶段最大间隔 2401 ms。模拟 GB H.264 1280×960 25 fps + PCMA 八轮 480 帧匹配，0 次冻结，ACK 到 IDR 最长 1881 ms，最大到帧间隔 42.72 ms。H.265 Main 320×240 + PCMU 四轮 64 帧匹配。

多接收方补发已实现。启用方式、接收方槽位与事件去重见运维文档。普通未发送队列仍为进程内队列，完整审计、外部接收方待验。资源页已接入编码状态、CPU、RSS、延迟、跳帧和队列统计。

本文件把 2026-12-21 与 2026-12-22 两条侧聊中提出、确认或反复追问的需求，按主题映射到当前仓库。审计只保留归纳后的需求和可核对的代码、测试、文档路径，不保存侧聊原文、凭据、访问地址、签名链接或其他秘密值。

审计范围包括 2026-12-21 的轻量分层、FFmpeg 取舍、Web 滤镜配置和现场部署讨论，以及 2026-12-22 至 2026-12-24 的前端设计、播放故障、自动化中心、场景导演、媒体复合、性能治理和持久文档要求。状态以当前工作区为准，源码存在不代表已经打包、部署或现场互操作。

## 多接收方 Webhook（本地源码）

主接收方与附加列表合计最多 8 个。各自独立的单消费者队列、签名、重试、16 条投递记录，未启用时不启动发送协程。配置改动重启生效。TestWebhookSlowReceiverIsolation 在本机阻塞一个接收方，验证其队列积压 1 条、丢弃 1 条，另一端收到 3 次状态转换，重复采样无重复通知。TestWebhookReceiverList 覆盖模板、默认值、容量、重复地址；TestWebhookListDocumentOwnership 覆盖脱敏、交换、重复引用、旧客户端保留与显式删除。Chrome 桌面、手机、只读回归通过，包括附加接收方新增、保存、刷新、删除、独立折叠与状态轮询。Standard 与 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet 和 git diff --check 通过。现场接收端待验。

## v0.9.26-dev · Windows Standard 已部署

GitHub main 已核对 da1d460。Standard 与 race 各 25 包、Lite 和 Lite-Web race 各 20 包、vet 通过。18 包完成凭据扫描、SHA256、版本与 SBOM 校验。Windows Standard 可执行文件 SHA256 为 8e1a75883b1ab13dddf4c923e28d806527c196d540cf8e33ece7bd4198b7a5eb，与现场一致。备份存在，开机任务启用且运行，Web 监听全部 IPv4，匿名访问 401，目标 119 已注册。

现场 LAN HTTP Chrome 390px 预览首帧 1862 ms、61 帧中 60 次变化、最大间隔 392 ms、尾部 185 ms。1366px 首帧 586 ms、122 帧中 121 次变化、最大间隔 256 ms、尾部 63 ms。两次各开关一个请求，页面无报错或横向溢出。运行 74 秒输入 1847 帧，25 fps，RSS 26.23 MiB、私有 58.28 MiB、堆 3.79 MiB、运行时 21.48 MiB、249 句柄、18 协程，FFmpeg 已回到零。GB 平台解码与音画偏差仍待验证。

本机 TestDirectorBrowserAgainstLiveGateway 使用合成 RTSP，预览 88 帧最大间隔 900 ms，监看 38 帧最大间隔 837 ms，中断恢复组 50 帧最大间隔 3100 ms，滤镜 RTSP 358 个 AU 中 350 种负载，最大间隔 839 ms。7 个预览请求全部关闭，导航后后端处理器为零。

## v0.9.26-dev · 编码分支回看与关键帧复用（本机）

资源监控补充分支回看，沿用状态采样。Chrome 工作台桌面、手机与只读回归通过，覆盖滑块、重启清理、采样容量、数值导出和首帧未到。TestRepeatedParameterSetOwnership 验证 H.264/H.265 重复参数集处理在复用输入切片时零分配，变更参数集时保留旧帧。source 包 race 通过。

本机 STREAMBRIDGE_TEST_PLAYBACK=1 独立验证 GB 发送与解码，H.264 1280×960、25 fps、GOP 50、G.711 A 律，8 轮 480 帧匹配，最长 ACK 到 IDR 1881.2 ms，最大到达间隔 40.65 ms。H.265 Main 320×240 搭配 μ 律加速回放，4 轮共 64 帧匹配。此测试直接构造 AU，实际 RTSP 输入、现场平台和浏览器另验。

Windows 上一版 v0.9.25-dev 运行 1448 → 2378 秒，帧计数 36200 → 59452，RSS 28.61 → 28.59 MiB，私有 60.37 → 60.29 MiB，堆 5.67 → 5.58 MiB，运行时 26.06 MiB，GC 1695 → 2666，协程 18、句柄 250、线程 18、网络端点计数 5。两个采样点均无点播和 FFmpeg 进程。负载长测与接收端音画同步待验。

## Webhook 投递记录（本地源码）

启用 Webhook 时保留最近 16 条完成结果，固定内存环，复用后台投递线程，快照按新到旧复制。无新增网络任务。工作台可展开查看完成时间、结果、HTTP 状态、请求次数和含退避总耗时。TestBoundedDeliveryReceipts、TestRetryPreservesSignedEventAndCounters 和 TestRetryExhaustionAndShutdown 核对环回绕、快照隔离、脱敏、重试和取消。Webhook 和编辑器 race、Chrome 桌面、手机及只读流程通过。多目标与补发见 v0.9.27-dev。

## v0.9.25-dev · 资源历史与媒体负载

Windows Standard 已安装且与包内哈希一致，开机任务运行、旧版备份存在，全部 IPv4 监听、匿名 401，119 注册。Chrome 390px 局域网 HTTP 首帧 1722 ms，其后 15 秒内 61 帧、60 次变化，最长间隔 1241 ms，尾部 10 ms，1 个请求已关闭。运行 50 秒时输入 1248 帧、RSS 23.29 MiB、私有内存 55.81 MiB、句柄 245、FFmpeg 0。

普通测试和 race 各 25 包，Lite 和 Lite-Web race 各 20 包，vet 与 18 份安装包 SHA256、SBOM、凭据审计及版本核对通过。Windows Standard SHA256 26d143c0ca25b34edc230f087add42efb95afcb31632a70948ff6be3df039ca3。前版进程运行 1875 秒时累计 46876 帧，25 fps，RSS 27.08 MiB、私有内存 58.73 MiB、堆 3.69 MiB、运行时 22.30 MiB、GC 2950 次、句柄 266、协程 18、线程 19、套接字 5，FFmpeg 和 GB 会话为零。

资源页在同一时间游标下显示出流源数、源合计码率、GB 会话、滤镜与预览进程数。复用浏览器内最多 720 个样本，每个样本新增三个数值，导出仅含数值。视频源重试计数变化、主备切换或帧计数倒退时清理该路输入曲线。Chrome editor-smoke 桌面、390px、320px 溢出检查与只读流程通过。首次测试因模拟基线前存在更早的真实轮询样本，改为从最后一个轮询样本构造测试窗口，保留峰值与增量断言。

Windows v0.9.24-dev 同一进程运行 405 / 855 / 987 / 1178 / 1258 秒采样，RSS 25.64 / 26.94 / 26.93 / 26.82 / 27.02 MiB，PrivateBytes 57.57 / 58.71 / 58.67 / 58.53 / 58.72 MiB，句柄 250 / 273 / 268 / 266 / 266。末次堆 3.54 MiB、运行时 22.30 MiB、GC 2038 次、18 协程、19 线程、5 套接字。各采样点 GB 会话与 FFmpeg 均为零，输入累计 31450 帧。运行 1334 秒时 GB 会话与 FFmpeg 各 1，RSS 27.26 MiB、私有内存 58.92 MiB、句柄 271、协程 24、套接字 7。1414 秒时会话和 FFmpeg 均为零，RSS 26.93 MiB、私有内存 58.59 MiB、句柄 266、协程 18、套接字 5。两次采样间输入增加 2000 帧。单次回落可见，长期重复点播仍待测。

## v0.9.24-dev · 手机预览背压（已部署）

单路实时 MJPEG 两档均支持会话内降帧。节省流量档遇到持续积压、有效 JPEG 分片传输或前次写出达到 3.5 秒，自动模式向同源接口反馈一次。网关按最小 480 ms 间隔发送完整 JPEG，复用解码器、遮罩和缓冲区。增加一个会话 ID、认证摘要、间隔和原子开关，随预览名额释放。只降低发送量，输入解码仍在运行。手动选择、对照和历史回放独立。Chrome 桌面、390px 和只读冒烟通过，模拟分片中断后保留单连接和变化像素。

Windows Standard SHA256 a62b58325ba0ee48b7bff67a3e07e399b7b98a35ef804a948432f5758cbedd3b，开机任务运行、备份存在、全 IPv4 监听、匿名 401，119 注册。启动 84 秒 RSS 23.84 MiB、堆 4.61 MiB、244 句柄，FFmpeg 0。390px HTTP Chrome 首帧后两轮各观察 15 秒，首帧 1902 / 289 ms，65 / 61 帧，64 / 60 次变化，最长间隔 1790 / 516 ms，尾部 84 / 32 ms。两轮各开启和关闭一次，无页面错误。现场未证明降帧触发，仍需长期弱网和 GB 接收端实测。

本地 Standard、race 各 25 包，Lite、Lite-Web race 各 20 包，vet 和 18 份包审计、版本、校验和通过。TestDirectorBrowserAgainstLiveGateway 已将清晰度切换时的名额重试和降帧反馈分开计数。反馈前后同一请求持续出画，遮罩像素通过，主预览 96 帧、最长间隔 1101 ms；监看 41 帧、639 ms；主动中断恢复 2401 ms。滤镜 RTSP 389 个不同负载、最长间隔 1039 ms，7 请求全部释放。

## v0.9.23-dev · 播放诊断与预览恢复

Windows Standard 已部署，SHA256 6599cfc951690db00918c5347091813081c98e799d1c13f4a5d0f488f9c789c3。任务开机启动、运行中，旧版备份存在，监听全部 IPv4 网卡，匿名 401，119 注册。Chrome 局域网 HTTP 工作台首帧后观察 15 秒。1366px 首帧 581 ms，87 帧、86 次变化、最长间隔 1297 ms、尾部 1271 ms。390px 首轮首帧 3129 ms，14 帧、13 次变化，最长间隔 5122 ms、尾部 6922 ms，连续性验收失败。复测首帧 658 ms，60 帧、59 次变化，最长间隔 993 ms、尾部 151 ms。三轮各关闭一个请求。启动 124 秒时 3099 帧，RSS 24.88 MiB，堆 4.08 MiB，句柄 253，FFmpeg 0。上一版运行 2912 秒时 RSS 26.71 MiB，句柄 301，跨版本样本不能判断泄漏。

Standard 25 包、Lite 与 Lite-Web race 各 20 包、vet、18 份安装包审计和版本校验通过。Standard race 首轮 TestRestoredVariablesRefreshAssetsAndRetireWatcher 重试超时，定向 5 次及整套 25 包重跑通过，原因待查。TestDirectorBrowserAgainstLiveGateway 回环 H.264 主预览 85 帧、最长间隔 902 ms，监看 35 帧、1914 ms，主动中断恢复 3102 ms。滤镜 RTSP 365 个访问单元、355 个不同负载，最长间隔 1914 ms。7 个预览请求全部释放。真实 GB 接收端仍待验。

展开运行状态的视频源「播放诊断」，可查看输入 SPS 对应的 codec_parameter、Profile、Level IDC，以及当前浏览器对 WebCodecs、MP4 MSE 和原生 FLV 的支持声明。HEVC 分别检查 hev1 和 hvc1。此处不创建解码器，平台转码、解封装、连续出画和音画同步需另验。工作台复用既有轮询绘制帧率和码率，前 64 路每路最多 60 个样本、保留五分钟，间断超过 12 秒断开曲线。锁定清除，浏览器解码能力缓存上限 16 项。

单路实时自动预览在收到有效分片头后检测 JPEG 传输停顿。传输或前帧写出达到 3.5 秒时直接转入节省流量模式。等待首个分片头沿用首帧期限。已完成的慢帧先显示再切换。桌面和手机 Chrome 模拟测试覆盖趋势图像素、重连清理、诊断展开与刷新。桌面另测分片停滞、无头等待和慢帧留图。上一轮场景联调曾测得 3737 ms 停顿，复测通过仍需跟踪。

## v0.9.22-dev · Windows Standard 实测

标准与 race 各 25 包，Lite、Lite-Web race 各 20 包，vet、Chrome 桌面/手机/只读和 18 包审计及校验通过。现场哈希 2fc9b93b56771cc006a00ec8884e87b8ef182713651aee96b2b050b6db03a641，备份存在，开机任务启用且运行，监听全部 IPv4，匿名 401，输入持续增长，119 注册成功。

HTTP Chrome 首帧后各观察 15 秒。桌面首次首帧 14600 ms、2 帧、1 次变化、最长间隔 9633 ms、尾部 5385 ms，连续性失败。第二次首帧 1882 ms、78 帧、77 次变化、最长间隔 956 ms、尾部 56 ms。手机视口首帧 1590 ms、62 帧、61 次变化、最长间隔 524 ms、尾部 71 ms。4 条请求全部结束。五间隔策略未覆盖严重停顿，需继续修复。现场未直接采集降频确认，GB 平台播放器待验。

## v0.9.22-dev · 同连接预览限帧（本地）

默认单路 MJPEG 收帧持续落后时，先在当前请求内降低 JPEG 发送频率。每个普通预览名额只保留一个随机 ID、认证摘要和原子开关，退出即失效。额外反馈限一次，受同源与账号约束，沿用原有读缓冲和解码器。该阶段节省网络流量，解码和 JPEG 编码开销仍在。二次拥塞才切换低分辨率。手动选择、对照和回放独立。

TestLivePreviewRateOwnership、TestReducedPreviewDropsWholeFrames 和预览定向 race 通过。TestDirectorBrowserAgainstLiveGateway 注入六次 570 ms 浏览器处理延迟，原请求收到降帧确认且遮罩有效，监看 38 帧、最长间隔 842 ms。另行主动中断解码器后含恢复最长 3102 ms。共 7 个预览请求全部关闭，离开后处理器归零，滤镜 RTSP 333 个访问单元、322 个不同载荷、最大间隔 849 ms。真实 LAN 与 GB 平台接收另验。

## v0.9.21-dev · 局域网预览自适应

实时单画面 MJPEG 由浏览器按五个间隔检测持续积压，保留画布、遮罩草稿和重连次数，等待旧 reader 释放后再降档。手动选择优先。每个自动模式连接使用三个数值计数器，复用现有计时和帧头。Chrome editor-smoke 桌面、手机、只读通过，模拟延迟关闭、持续写阻塞、短突发和低帧率。TestDirectorBrowserAgainstLiveGateway 回环 H.264 相机与实际网关联调通过，浏览器 97 帧、最长间隔 1037 ms，监看恢复含中断最长 2300 ms，7 请求全部关闭，离开后处理器归零。并行滤镜 RTSP 303 个不同访问单元，最大间隔 937 ms。平台接收和长期资源待验。

Standard、race 各 25 包，Lite 和 Lite-Web race 各 20 包，vet 与 18 个安装包校验和、SBOM、凭据审计通过。Windows Standard 已更新，SHA256 638f016ca58efb1200ccaedbbf3ce0ca25f2e892f4966f2897b777f0fa7dc48d，开机任务运行，旧版备份存在，所有 IPv4 网卡监听，匿名 401，GB 119 注册成功。局域网 HTTP Chrome 首帧后各看 15 秒。1366 px 视口自动降至 480×270，首帧 1627 ms、46 帧、45 次变化，最长间隔含切换 2963 ms，末帧等待 28 ms，3 请求均关闭。390 px 视口首帧 1053 ms、62 帧、61 次变化，最长间隔 516 ms，末帧等待 70 ms，1 请求关闭。两端无页面错误和横向溢出。启动 120 秒后输入 2994 帧、RSS 30.24 MiB、堆 6.20 MiB、句柄 252、FFmpeg 0。桌面切换时的停顿仍需优化。

## v0.9.19-dev 实时预览恢复

Chrome 本地集成已覆盖实时兼容预览收到完整结束边界后的自动重开，恢复画面变化、遮罩像素和处理器回收见 verification.md。单次打开最多三次重试，历史回放和对比保持手动。现场效果待验。

## v0.9.15-dev Windows 资源采样

工作区增加 Windows 线程与本进程 TCP/UDP 端点计数，按需共享五秒缓存。TestWindowsProcessResourceEndpoints 在 Windows 独立测试进程中打开回环 TCP 和 UDP，连同 TestResourceStatusProcessCounters、TestOwnerRows 三项通过。Linux 本机资源定向 race、Chrome 桌面、移动、只读回归通过。Standard 和 Standard race 各 25 包、Lite 与 Lite-Web race 各 20 包以及 vet 通过。18 包校验和、SBOM、凭据审计通过。Windows Standard 实装哈希匹配，旧版备份存在，开机任务启用且运行，监听全部 IPv4，匿名访问返回 401，输入 25 fps，GB 119 已注册。桌面和窄屏 Chrome 局域网预览连续变化，关闭后 FFmpeg 归零。平台端解码和长期资源趋势仍待验证。

## v0.9.14-dev 场景与自动化

场景工作区支持手机点选多层、选择全部动画轨道、批量平移与对齐播放头。Chrome director-smoke 覆盖双轨调整、越界整批拒绝、锁定、撤销重做、手机多选和离开后读者归零。操作仅改变草稿的轨道开始时间。

### MQTT 客户端细粒度授权

该版本的 Standard 通过 `workflow_account` 绑定客户端和集成账号，执行前按同一图版本核对变量、场景和录像权限。当前源码还可按精确写权限订阅[固定变量主题](workflows.md#mqtt-变量直写)。详见 workflows.md。TestMQTTWorkflowBrokerToWebAndTTL 验证本机两种订阅模式、变量精度和过期，TestMQTTWorkflowAccountRechecksDestination 验证图改版后重新授权。定向 race 和 Chrome 1366/390 px 工作流、双客户端保存与重新载入通过。18 包 SHA256、SBOM、凭据审计通过，Windows Standard 已部署。现场 MQTT 业务授权和场景修改未实测。

## v0.9.13-dev 起播诊断

本机验证请求丢失时 PLI/FIR 重传及预算，运行状态页展示反馈重试、提交失败与轮次。指标含义见 operations.md，协议测试和旧版资源采样见 verification.md。接收端长时间播放待验。

## v0.9.12-dev 低帧率与资源监控

资源工作台按进程类别筛选已完成本机浏览器验证。低帧率预测帧解码和时间戳回归见 verification.md。实际平台播放器、长时负载、场景切换停顿仍待验收。

## 最新交付增量

v0.9.5-dev 已增加 Standard 自动化服务账号，精确到变量读写、事件录像触发和工作流图。授权定义在私有文件，账号管理界面和多租户隔离待完成。

v0.9.4-dev 本机已验证监看账号范围隔离，按画面授予状态或预览、截图权限。尚缺录像分级访问、租户管理和工作流细分权限。

v0.9.3-dev 源码和本机回归覆盖等待关键帧、进程启动、首帧输出分段计时及过载后短期重新点播。等待现场复测，详见 [滤镜处理](filter-processing.md)。

v0.9.2-dev 已完成 18 份跨平台包审计与 Windows Standard 更新。现场局域网 HTTP 原画预览在桌面和窄屏 Chrome 持续出帧，停止后解码进程回收。资源页分列网关和编码子进程，支持队列与丢帧详情以及数值采样导出。现场 GB 端持续解码、长时资源曲线与编码启动积压仍需单独核对。历史条目按各自版本解读。详见 [验收记录](verification.md)。

## 状态口径

| 状态 | 判定依据 |
| --- | --- |
| 已实现 | 当前分支有可到达代码路径和入口 |
| 本机验证 | 对应标准、race、fake peer、编码解码或浏览器测试通过 |
| 浏览器验证 | 真实 DOM、操作、响应式布局和页面请求通过 |
| 已打包 | 指定产物已构建，校验和与凭据扫描已完成 |
| 已部署 | 指定版本已安装到目标机并检查服务配置 |
| 现场验证 | 授权设备、平台或浏览器链路已观测到目标行为 |
| 部分 | 只有部分子能力完成，或实现边界小于侧聊要求 |
| 未实现 | 当前没有可用代码路径 |
| 待外部验证 | 本机部分已有证据，真实硬件、平台、播放器或模型仍缺证据 |

## 侧聊中明确提出但此前容易遗漏的项目

| 项目 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| Windows 现场 HEVC 浏览器兼容 | 历史故障已记录，当前输入和播放结果待复测 | internal/quality/quality.go、滤镜视觉测试、现场诊断记录及 docs/protocol-matrix.md「HEVC 浏览器故障的历史记录」 | 旧部署时摄像机为 4K H.265，平台页和诊断出现 codec 不支持线索；用户后来确认摄像机切回 H.264。旧记录不能代表当前输入，也不能证明切回后能播放 |
| H.265 RTSP→GB 及滤镜→GB 播放组合 | fake RTSP→source→PS→GB 原画、含 B 帧 H.265 原画及 RTSP→source→滤镜→PS→GB 都独立解码通过 | `TestRTSPH265SourceToGBDecodedPlayback`、`TestRTSPH265BFramesSourceToGBDecodedPlayback`、`TestFilteredH265ToGBDecodedPlayback` race 连跑三轮；覆盖 64/26/16 个变化帧、PTS/DTS 重排、G.711 μ-law、GOP 中途加入、BYE 与订阅回收 | 只有本机 fake peers；真实摄像机、平台和浏览器仍待验证 | 4K/profile/位深实机组合、现场接收端连续解码和长时音画偏差 |
| Standard/Lite-Web/Lite Web 字段矩阵 | 50 种配置结构、440 个命名 YAML 标签的名称与编辑接口检查已接入测试 | [字段与版本](configuration-matrix.md)、`TestConfigurationMatrixFields`、`TestConfigurationMatrixBrowser` | 三版配置检查、两版浏览器已验。逐项媒体效果和跨设备兼容性按对应专项继续验收 |
| 在播修改保持会话 | 部分 | internal/app/variant.go、internal/app/reload_test.go、internal/app/detections_test.go | 模板绑定变化可能重建 GB/RTSP route，需现场测会话、SSRC、关键帧、音画和最长停顿 |
| LAN HTTP 预览回退 | 源码与浏览器验证 | internal/editor/mjpeg.go、internal/editor/preview.go、scripts/director-smoke.cjs | 现场嵌入式 WebView、HEVC 和不同浏览器仍待测，部署包需包含最新回退路径 |
| Web 工作台专业视觉 | 浏览器验证 | internal/editor/web/director.js、filters.js、style.css、scripts/director-smoke.cjs | 仍需逐页截图审查、真实网关数据、更多窄屏和可访问性组合 |
| 全站滤镜逐项视觉验收 | 本机视觉组 26 项全部通过且无跳过；真实 DOM desktop/mobile editor/director smoke 通过 | TestAdaptiveSelectRecovers 与 filter Visual tests；scripts/editor-smoke.cjs、scripts/director-smoke.cjs；docs/filter-processing.md | UI 每个枚举完整处理帧、在播切换和跨分辨率性能成本仍需覆盖表与接收端验证 |
| PTS 说明与回绕 | 状态页已区分扩展视频 PTS 和连接时长，并有 32 位回绕提示 | internal/media/clock.go、internal/editor/web/app.js、docs/architecture.md | 长时间现场回绕行为仍待补；GB playback 面板显示的是线上低 32 位 PTS，不是扩展值 |
| Windows RSS 上升调查 | v0.9.0-dev 现场 31 次采样有 25 次有效，已分采 WorkingSet/PrivateBytes/live heap/runtime sys/handles/threads/sockets/goroutines/FFmpeg | docs/verification.md 中的现场样本和当前只读采样任务 | 初步活动 FFmpeg 子进程工作集峰值约 260 MiB，滤镜空闲后回收。仍需连续 30 分钟无缺测和受控循环回落验证 |
| 受控 Web 登录码持久性 | 受限配置要求已记录 | internal/editor/server.go、部署配置边界 | 只允许受控注入，必须确认重启后登录和日志、源码、产物、报告均无秘密回显 |
| RTSP 到 RTSP 纯输出 | 部分 | internal/rtspout、配置和 fake reader/publisher 测试 | 纯 RTSP 无 SIP、主动发布、多路径鉴权与 GB 并行需要端到端矩阵 |
| 同源多时间点与虚拟通道 | 历史偏移能力已实现。源级虚拟通道支持 `source#channel` crop variant、独立 ID/区域/输出尺寸/filter、独立 RTSP 输出和可选 GB targets。配置 GB targets 后由独立 `source#channel` Binding 复用 variant 进入现有 Catalog/INVITE 路径 | history ring/replay、config/app virtual channel、editor API 和 config target tests 覆盖范围、校验、状态、复用 source Fanout、订阅和能力矩阵 | 按 `recording_read` 单独授权录像，数字视角支持预览 `source#channel`。现场输入、平台 Catalog 与接收端解码待核验。物理 ONVIF 独立授权 |
| 场景视频插播与素材音频 | Standard 受控 full-frame video 图层支持 EOF 恢复、camera/mute/asset/mix 音频 | TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask、TestSceneAudioPlayback 覆盖像素、PTS、遮罩、音轨和 worker 回收；Chrome smoke 覆盖素材选择 | v0.8.9-dev 已部署，现场未触发素材插播；真实接收端未验收 | 多目标持续播放、坏素材/断流、CPU/RSS/暂存盘峰值和现场音画互操作 |
| 受限脚本和完整工作流 | Standard 支持有界表达式、脚本与共享动作跨图引用、版本化 DAG、手动/HTTP/MQTT 输入、周期/日历/告警触发和隔离回放。主配置内联、独立部署文件和 Web/API 共用定义校验 | `TestWorkflowScriptReference*`、`TestWorkflowActionReference*`、`TestWorkflowMetrics*`、`scripts/workflow-smoke.cjs` 与 `scripts/script-studio-smoke.cjs`。已验原版本回放、静态目标授权与按入口统计 | 外部输入仅保留执行摘要。整图递归、动态目的和链式引用禁止。多租户权限和第三方 broker 管理另验。[归档策略](workflows.md#跨重启的执行记录与定时样本) |
| 独立脚本工作室、热发布与温度滞回 | Standard 工作台支持高亮、中文补全、模板、定位、版本和隔离调试；阈值按固定布尔键原子读取与更新 | `scripts/script-studio-smoke.cjs` 实网关桌面/手机 Chrome；`TestWorkflowHysteresis*`、导演浏览器回归 | 合成视频端到端已验；打包、现场温度源及 GB 接收端待验 |
| 多 MQTT、RabbitMQ、工业协议 | 网关可配置一个主 MQTT 客户端和最多 8 个附加客户端。每个客户端最多 8 条固定变量直写映射。外置工具支持 RabbitMQ、WebSocket、Modbus TCP/RTU、OPC UA、串口、CAN，四类进程可选本机状态汇总 | Linux Python 39/39 通过，含 7 项实际 Standard 子进程与回环假端，覆盖消息确认、失败重投、采集、空闲重连、动态框与资源回收。[适配器状态](../tools/telemetry/README.md#本机查看适配器运行状态) | 编辑员按运行槽位[汇总外部连接](workflows.md#外部连接快照)，可筛选当前异常和已恢复的连接。外置进程的启停及设置由部署端管理，真实设备和第三方 broker 待验 |
| Standard/Lite/Lite-Web 全平台交付 | 历史记录中 v0.9.0-dev 的 18 个包已重建，六平台/架构、专属 CycloneDX 1.5 SBOM、SHA、包结构和秘密扫描通过 | docs/verification.md 和 dist/v0.9.0-dev/SHA256SUMS | Windows Standard v0.9.0-dev 已部署且哈希与候选一致；其它版型实机、签名发布与接收端互操作仍待验证 |

## 一、产品初心、版本边界与性能约束

| 侧聊要求 | 当前状态 | 代码或文档证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| 全平台共同追求极致性能和低占用 | 已记录 | docs/architecture.md、docs/cpu.md、docs/roadmap-and-acceptance.md | 需要按 Windows、Linux、macOS、ARM、ARMv7 采集统一指标，不以单点 RSS 结论代替趋势 |
| 单次 RTSP 拉流、原画直通、共享 PS/编码/素材 | 已实现基础路径 | internal/source、internal/media、internal/filter、docs/architecture.md | 多功能叠加时的每路成本、池化回收和长时稳定仍需专项基准 |
| 慢目标隔离、有界字节/帧数/年龄队列 | 已实现。默认每目标 2048 KiB / 500 ms / 64 帧，0 表示使用默认值；每队列只额外保留一个达到/超过预算的随机访问帧，普通预测帧不获额外预算。RTSP 分片累计和解码后 AU 上限 8 MiB，fanout 与 PS muxer 拒绝超限 AU。AU 元数据按值入队，源切片共享只读 | internal/config/config_test.go、internal/source/video_test.go、internal/media/fanout_limits_test.go、unit_fanout_test.go；最终 fanout benchmark 0 allocs/op | 需要现场延迟 ACK、大关键帧突发和释放原因指标 |
| 音频直通，音频丢包不触发视频等待 | 源码和本机测试已有 | internal/source、internal/media、恢复测试 | 现场 G.711 丢包和视频随机访问帧恢复仍待测 |
| FFmpeg 仅在滤镜/转码时启动 | 已实现 | internal/filter/run.go、internal/ffmpeginfo、docs/operations.md | 外部 FFmpeg 版本、硬件后端、子进程 RSS 与温升需跨平台实测 |
| Standard 包含 Web、ONVIF、滤镜和转码 | 部分实现 | build tags、control.go、filter、Web 路由 | 当前包和部署版本要重新核对，不把旧部署版本当作当前工作区能力 |
| Lite-Web 保留 Web/直通/诊断，移除 ONVIF/FFmpeg/滤镜 | 源码边界存在 | internal/app/control_liteweb.go、filter/lite.go | 需要构建产物、页面隐藏项和不支持错误的完整验证 |
| Lite 保留最小直通、YAML、热更新和诊断 | 源码边界存在 | internal/app/control_lite.go、Lite tests | 需要容量表、启动开销、ARM/ARMv7 产物和文档同步 |
| 原画、Lite、Lite-Web 不因扩展常驻开销膨胀 | 设计约束 | docs/architecture.md | 需要冷启动/空闲/每路/每目标/每滤镜的预算实测 |
| 功耗、温升、降频和持续帧间隔 | 未验证 | 仅架构规则 | ARM 和现场设备需长时测量，无法测量时记录边界 |

## 二、交付、部署和文档

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| GitHub Actions 自动生成六个平台产物 | CI 与 package script 覆盖六个平台/三 edition；本机 package script 会审计 CycloneDX 1.5 SBOM、文件结构、秘密特征和 SHA-256 | .github/workflows/ci.yml、scripts/package.sh、scripts/audit-packages.py、docs/verification.md | GitHub Actions 在线流水线、发布签名和 ARM 实机仍未验证 |
| 包中不含凭据、日志和签名链接 | 打包检查拒绝凭据特征和不安全归档路径，包结构由脚本明确校验 | scripts/audit-packages.py、scripts/test_audit_packages.py、docs/verification.md | 最新 18 个归档通过本机检查；GitHub Actions 运行仍待观察 |
| Windows Standard 部署、自启动、本机 Web 访问 | Windows Standard v0.9.0-dev 已部署，exe SHA 匹配。计划任务 Enabled/Running、有 Boot trigger，监听 0.0.0.0:18080 | docs/verification.md：根页面 200、匿名状态 401、认证状态正常、H.264 输入 streaming、target-119 registered | 当前会话为 0；平台网页持续渲染和音画同步仍待观察。部署中自动回滚竞态已修正，失败尝试后的旧服务已恢复并通过新版替换 |
| Ubuntu 先不部署 | 边界明确 | 侧聊部署约束、路线文件 | 不应把 Ubuntu 邻居发现或本机模拟当成部署完成 |
| 中文快速上手、配置、多平台、低配、排障 | 文档已有大部分 | docs/operations.md、docs/architecture.md | 需补本审计链接、三版本差异、预览回退、素材目录和真实能力矩阵 |
| 文档持久记录所有需求和状态 | 已有路线与场景文档 | docs/roadmap-and-acceptance.md、docs/scene-director.md、本文件 | scene-director.md 本轮由主线程更新，需把本审计的遗漏逐项回填 |
| GitHub 网络失败不阻塞本地开发 | 过程约束已记录 | 路线文件 | 交付报告应区分本地实现、打包、部署和待推送，不重复耗时重试 |

## 三、媒体协议、播放和现场流畅度

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| H.264/H.265/G.711 A/U 能力矩阵与接收端边界 | H.265 RTSP→GB 原画和 H.265 RTSP→H.264 filter→GB 已有本机独立解码 fake-chain 测试；其他组合按矩阵分别验证 | docs/protocol-matrix.md、`internal/gb28181` playback tests、`internal/filter` tests、RTSP/SRT/WHIP fake tests | SRT 私有 G.711 映射、WHIP 接收端、HEVC profile/位深/B 帧、真实接收端音视频同步仍需独立验证 |
| RTSP Server 多路径鉴权与主动发布 | 源码和 fake tests | internal/rtspout | 多路径权限、纯 RTSP 与 GB 并行现场互操作未验证 |
| 首帧等待、首帧后停帧和内容变化分离 | Linux 单台实体摄像机与公网平台两路点播实解 398、397 张变化帧，逐帧比对来源，记录对话、到达间隔和释放 | [双路实测](verification.md#实体摄像机至公网平台双路点播)、[信令与点播阶段](playback-timeline.md) | Windows 现场、平台网页渲染、长播与首轮同时请求中一路无 INVITE 的原因仍待验证 |
| H.265 4K、高低码率、分辨率切换、B 帧、长 GOP | 本机双 GB 接收端实解 4K 突发和 5 fps 长 GOP，主备切换另验跨分辨率及 Main10 B 帧 | [双接收端](verification.md#双-gb-慢端4k-突发与长-gop) · [主备切换](source-recovery.md#hevc-main10-与-b-帧的主备切换) | 现场摄像机配置、平台封装和浏览器版本仍待确认，不可把旧 H.264 720p 结论外推 |
| RTP 丢包按 SSRC/序号区分音视频 | 本机注入单独音频丢包、视频丢包、包序对调和 SSRC 换代，H.264/H.265 等带参数集的随机访问帧恢复 | [计数实测](verification.md#rtsp-交错传输与丢包统计) · [大帧恢复](verification.md#双-gb-慢端4k-突发与长-gop) | 实际网络抖动、摄像机反馈与恢复间隔待测 |
| PTS/DTS/RTP 回绕、音画同步 | 本机回环验证不同起点、双向换绑、RTP 和 PS 跨圈以及带 B 帧的画面顺序 | [双时钟](verification.md#gb-换绑时的双时钟) · [帧与音频](verification.md#gb-多目标时钟平移与慢端回收) | 跨整圈的现场长时样本仍待验证 |
| TCP ACK 积压、慢目标和大关键帧 | 本机验证延迟 ACK、限制 TCP 窗口、单个额外 IDR、8 MiB 超限计数和恢复 | `TestRTSPBurstDualGBPlayback`、[队列与资源](queue-observability.md#单路-rtsp两个-gb-tcp-接收端与大帧回收) | 实际平台阻塞和长时趋势待验 |
| 浏览器 MSE/WebCodecs/HEVC 兼容 | 有 WebCodecs 和 MJPEG fallback | internal/editor/preview.go、mjpeg.go、browser smoke | 真实浏览器、WebView、硬解、HEVC profile/位深和 MSE 错误需分段归因 |
| 播放中热更新保持 GB/RTSP 连接 | 部分 | app reload/detections tests | 绑定切换、编码/音轨协商变化可能要求重连，需显示原因并测真实接收端 |
| 资源和连接回收 | 有测试和采样 | app/media/resource tests | 需要现场重复点播、预览取消、滤镜热切、重连和慢目标长测 |

## 四、Web 工作台和前端产品设计

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| 专业统一视觉系统，避免粗糙模板感 | 浏览器 smoke 和截图已覆盖场景页 | internal/editor/web/director.js、filters.js、style.css、scripts/director-smoke.cjs | 仍需逐页截图审查、真实网关数据、更多窄屏和可访问性组合 |
| 实时预览、右侧属性、底部图层条 | 已实现 | director.js、filters.js、director smoke | 真实网关数据、完整素材和多场景密度仍需复核 |
| 场景/滤镜模板库、复制、微调、排序、启停、目标分配 | Web 有 13 个分用途内置滤镜预设，选取不会写入配置或启动正式输出；已有模板复制、编辑、导入导出和目标关联 | editor smoke 检查暗光降噪、去雾、黑白、镜像、Logo 水印的真实 DOM 选择和草稿边界；filter visual tests 核对处理原语 | 支持跨源批量分配及撤销。本机双路 GB 在播换绑、同模板编码复用和回收通过。独立模板版本库与平台接收能力另验。[在播验证](scene-director.md#同一摄像机两路-gb-在播换绑) |
| 画布拖动、吸附、缩放、多选、分组、批量锁定/显隐、撤销重做 | 源码与真实 DOM smoke 已验证 | filters.js、director.js、director-smoke.cjs | 对齐辅助、跨层多轨曲线和工作区布局保存仍缺 |
| 原画与效果滑动对比 | 支持并排、滑动、固定原画和静态参考，含隐私保护时仅展示保护结果 | 本机 Standard、WebCodecs / MJPEG 及持续 RTSP [实测](verification.md#编辑时的草稿替换和静态参考) | 真实移动终端、Firefox、Safari 与复杂图层成本另验 |
| 关键帧播放/暂停/逐帧/拖动播放头 | 源码与真实 smoke 已验证 | director.js、style.css、scripts/director-smoke.cjs | 预览是单图层浏览器近似效果，不代表 FFmpeg 全合成，需在运行输出核对 |
| 深浅主题、Logo、产品名和配置入口一致 | 配置/Web/API 品牌 schema 和工作台/登录页 Logo 编辑已实现 | desktop/mobile Chromium smoke 验证品牌名/色/主题/Logo 选择/上传/预览/保存与重载 | v0.8.9-dev 提供品牌与外观页面，含两个 Logo 设置入口；现场配置未修改 | 现场图片素材、对比度、辅助功能和窄屏完整页面复核 |
| 运行状态和诊断链路 | 部分实现 | status、quality、doctor、资源页面 | 源到处理到目标到浏览器分段可观测性和发送端不可观测边界需继续完善 |
| LAN HTTP、HTTPS、认证、CSRF/CORS | 部分 | editor server/preview tests | HTTPS 证书方案、远程 LAN、嵌入式浏览器和取消/重连需现场验证 |
| Standard/Lite-Web/Lite 字段级 Web 能力矩阵 | 核对各版入口、编辑接口、旧客户端保存与明确清空 | [配置回归](verification.md#配置往返与数字视角库) | Lite-Web 支持基本表单，离线编辑跨版模板提示运行所需版本。Lite 使用 YAML 和 CLI。深层条件组合与实机另验 |
| 工作台不因保存/应用误触发导演动作 | 已验证 | director smoke 统计 edit_preview_triggers=0 | 需要真实网关 API 回归和权限分层 |

## 五、滤镜、素材和在播热更新

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| 文字、中文、时间、动态数据叠加 | 已实现部分 | internal/filter、overlaydata、Web fields | HTTP JSON、多个 MQTT 数据源、动态内容权限和长时更新需补 |
| 图片水印、字体、受控素材目录 | 已支持受控导入、列表、probe、图片读取、视频 Range 读取和认证删除；Standard 可在滤镜页 probe 选择全屏视频层 | internal/assets、internal/editor/assets.go/tests、Chrome director/editor smoke、`internal/filter/video_scene_test.go` | 删除拒绝配置引用。Director 活动会话切换、Windows ffprobe 资源峰值和真实接收端仍待验证 |
| 全屏图片背景、contain、黑边、后置隐私遮罩 | 已实现并解码验证；视频图层另支持有限时替换和素材音轨 | internal/config/filter.go、internal/filter/graph.go、`video_scene_test.go`、`scene_audio_test.go` | 视频在每次 worker 启动前复制到受控暂存目录，需补持续输出与子进程资源峰值 |
| 隐私 mask/mosaic/blur fail-closed | 部分 | filter visual tests、配置顺序校验 | 需要故障注入、编码器崩溃、素材缺失、分辨率切换时确认不会回退原画 |
| 亮度/对比度/饱和度/旋转/镜像/裁剪/缩放 | 源码和部分视觉测试 | internal/filter/graph.go、visual tests | 逐项 UI 枚举、边界值、组合顺序和在播热更覆盖仍需形成结果表 |
| 马赛克、模糊、锐化、降噪、去雾 | 源码和部分视觉测试 | internal/filter visual tests | 需要低配 CPU/RSS、失败恢复和真实输出持续帧证据 |
| 编码器/分辨率/FPS/码率/GOP | 配置与 Web fields | config/filter/editor | 硬件编码器兼容、准入、音画同步和现场资源预算待测 |
| 关键帧运镜 | text/clock/image 支持位置/透明度，image 支持限制尺寸的 scale/rotation，crop 支持固定尺寸 pan；同 rendition 编码 worker 重启/输入 Discontinuity 相位连续；新场景配置和 idle 重新起播重置 | config keyframe boundary tests、filter FFmpeg encode/decode pixel tests 和 `TestAnimatedTimelineContinuesPhaseAcrossFilterWorkerRestart`；director-smoke 覆盖 scale/rotation/crop 控件和共享轨道 | 曲线控制、完整合成预览、低配与 4K CPU/RSS 预算和现场输出连续性仍待完成 |
| 原画直通不启动 FFmpeg | 已实现设计 | filter/app paths | 需多目标和空闲释放专项资源样本 |
| 热更新不泄露原画 | 部分 | active playback tests、privacy order validation | 需真实故障注入与关键帧期间安全占位验证 |

## 六、场景导演、场景素材和复合媒体

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| 常驻、临时插播、TTL 图层、fault 场景 | API/app/automation 已实现部分；insert+TTL 可安排 video layer 有限时插播和恢复仲裁基线 | internal/automation/director.go、internal/app/director.go tests、`video_scene_test.go` | 未测 Director 活动会话中的视频热切换、多输出持续播放、素材音轨/混音及现场输出 |
| set/insert/overlay/fault、优先级、冷却、防抖、取消、续期 | 本机验证 | automation/app/director tests | 真实网络、弱网和长时触发待测 |
| trigger_schedule、跨午夜、日期例外、DST、冷却重试、取消抑制 | 已实现并 race/浏览器验证 | internal/config/schedule_test.go、internal/app/director_schedule_test.go、scripts/director-smoke.cjs、docs/calendar-schedule.md | 现场平台的当地时区计划仍待实际运行验收 |
| 断流/告警专用场景 | fault/alert 部分实现 | director alert code/tests | 断流占位、占位素材和安全恢复仍需补 |
| 全屏图片/视频场景 | 已实现并 decode pixel 验证 | `internal/filter/video_scene_test.go` 与全幅图片视觉测试 | 视频仅受控本地素材、单滤镜一层、EOF 回摄像机、音轨沿用 camera/mute；长时资源和现场待验 |
| 拼接音轨选择 | Standard 可对每个拼接源指定单一路径 `audio_source`，省略时静音；所选 G.711 绕过 FFmpeg 视频处理并保持 A/U law 和 90 kHz PTS | internal/config/composite.go、internal/composite/run_test.go、docs/protocol-matrix.md | 不混音；真实 GB/RTSP 接收端音画同步仍待互操作测试 |
| 场景素材导入、校验、预览、复制 | 有界导入与认证图片/视频读取、受控删除已实现；Chrome验证本地 H.264 视频首帧解码 | internal/assets/catalog.go、internal/editor/assets.go/tests、scripts/director-smoke.cjs | 受控素材版本、局部换版、回滚和引用保护可用。在播插播保留本次文件，下次用新版本。网关视频与混音已在回环验证，现场接收端待验。 |
| 画布、属性、底部图层、timeline | 源码与 fake browser 验证；向导/专家切换和常用 layer 模板已可用 | director.js/style.css/smoke；video picker 经 `/api/assets` + probe 写入已检查文件 | 多轨、曲线、自由 PIP、完整资源估算和跨层对齐仍缺；图层分组和网页交互热点已由 Chrome DOM smoke 验证。Wizard smoke 不是实时网关媒体互操作 |
| 浏览器交互热点与烧录图层分离 | Standard 源码和桌面/移动 fake-browser smoke 已验证 | config/director.go、director.js、director-smoke.cjs：非重叠百分比区域、场景触发、认证 workflow/input 事件，并检查热点未进入编码 layer 数组 | 真实视频输出和实际工作流节点联动仍需现场/集成环境验证 |
| 场景资源模式、优先级降级和成本提示 | 未完整实现 | 仅 filter limiter/资源边界 | 需要资源中心、准入、降级原因和长期指标 |
| 同源多画格、多时间点、虚拟通道 | Standard 复合画面支持 grid/free 画中画、重复 source、每格独立裁剪/旋转/镜像/色彩/缩放、隐私遮罩和 0–60 秒时间偏移；相同 source+偏移共享订阅/解码，延迟画格共享最多 32 MiB/4096 AU 的引用式环形缓存。源级虚拟通道支持 RTSP 输出、独立 GB target 或主注册共享多通道 Catalog、INVITE 和独立录像 | `docs/composite.md`、`docs/virtual-channels.md`、internal/composite、internal/app、internal/gb28181 tests、桌面/移动 Chrome smoke | 按 `streams`、`history_read` 和 `recording_read` 分别授权，原画历史独立。真实接收端、4K 峰值容量与完整多轨自由画布待验。虚拟通道不控制物理 ONVIF |
| 主备摄像机切换 | fake RTSP 验证主路失败切备用，以及主路恢复后通过周期 DESCRIBE 探测回切。切换从随机访问帧开始，扩展 PS/RTP PTS 单调。运行状态包含探测次数、失败次数和最近成功时间 | `TestRTSPSourceReturnsToRecoveredPrimaryWithoutResettingTimeline` 等主备测试连续 5 轮通过，真实 Gateway Chrome 编辑和状态 smoke 通过。`TestGBFailbackProtectedResolution` 两版 FFmpeg 验证 H.264、H.265 输入跨尺寸切换、遮罩越界时静音与黑帧、原 GB 会话内恢复。[主备切换实解](source-recovery.md#h265-主备输入与-h264-受保护输出) | 主路仅 DESCRIBE 成功而 PLAY/视频不可用时的实际相机行为、现场视野与遮罩位置、资源及平台播放另验 |
| 数字 ePTZ、数字预置位、巡航 | Web 面板选择单个 GB/RTSP/SRT/WHIP 输出或虚拟通道，目标/通道使用其唯一 rendition ID 操作 DirectorScene crop。共享顶层滤镜可复制并只改选中目标绑定；未绑定虚拟通道可复制模板并只改本通道 `filter`。页面内巡航 5–3600 秒，锁定或离页停止。网关巡航可保存、停用和恢复，重启从首站开始。原画支持历史偏移、截图与裁剪 | `scripts/digital-view-smoke.cjs` 桌面/移动覆盖复制与绑定隔离、保存/应用门控、共享分支禁用、`source#channel` 作用域、场景、巡航和取消；`internal/app/director_test.go` 覆盖虚拟 rendition 直接调用 | `TestDigitalPreviewBrowserAgainstLiveGateway` 实测同路变焦、遮罩、历史及空闲回收。新增模板多占一个按需编码分支。独立库支持保存和复制裁剪几何。`TestDigitalPresetBrowserAgainstLiveGateway` 验证版本冲突、遮罩和调用恢复。现场接收端另验。[核对输出](digital-view.md#核对输出和查看历史) |

## 七、自动化中心、连接管理、变量和外部数据

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| Web/YAML/API 统一配置入口 | 共享配置校验存在 | internal/config、editor server | 所有运行时动作尚未统一到受限执行器 |
| HTTP JSON、多个 MQTT client、RabbitMQ、WebSocket、Webhook | Standard 支持有界 HTTP JSON 输入、一个主 MQTT 客户端、最多 8 个附加客户端和 Webhook。外置适配器支持 AMQP 消费确认、发布确认及 WebSocket 重连。投递回执核对账号、节点和载荷摘要，关键工作流可选跨重启入站去重 | `TestWorkflowReceipt*`、`TestWorkflowInputReceipt*` 和 `tools/telemetry/test_adapters.py`。网关与本机 AMQP、WebSocket 模拟端验证响应损坏、成功只执行一次及失败拒收。实际网关进程另验强制退出后拒绝重放结果未确认的请求 | 进程内去重最长十分钟、4096 项，可选持久子集最多 256 项。已支持按需读取连接状态。真实 broker、外置进程的远程启停和离线积压另验。[持久回执](workflows.md#跨重启入站去重) |
| 工作流脚本编辑器与模板 | 有界白名单表达式 DSL、语法帮助、脚本模板、单步调试与版本图编辑已实现 | workflow-smoke、automation/editor Standard/race tests | [按账号核对操作和结果](workflows.md#账号与操作审计)已接入工作流和脚本工作室。跨重启审计和通用语言进程沙箱待实现 |
| 变量中心类型、TTL、容量、命名空间、CAS、历史与动态文字绑定 | 有界web store、API/Web编辑与JSON文字绑定；单一有界检查器在TTL到期清空陈旧叠加 | internal/automation/variables.go、internal/editor/variables.go、internal/app/overlay.go、variables tests | TestWatchedVariablePixels 已通过合成 RTSP 在播换绑、TTL 清屏与持续像素检查。可选私有快照见 variables_persist.go。多主体精细授权及外部连接上下文仍待全面验收 |
| 设备集合、订单队列、最近记录与五分钟滚动统计 | Standard 支持六种单键原子操作、修订比对、到期淘汰、精确十进制和按需统计。工作流 `collect_variable` 固定操作和目的，服务账号需同键读写许可 | `TestVariablesQueueAtomicCASAndOwnership`、`TestVariablesWindowRealDecimalsAtOneHertz`、`TestWorkflowCollectionYAMLIngressAndReplay`、`TestVariablesCollectionBrowser` | 每键 4 KiB 与 300 项限制同时生效。跨键提交、可靠消费确认和租户级配额另行规划。[集合、队列和时间窗口](workflows.md#集合队列和时间窗口) |
| 复杂规则、定时/日历、重试/去重/防抖/限频 | Director 与工作流图已实现有界事件和日历调度。Standard 工作流支持固定周期、日历时段与日历内周期，可按私有检查点最多补跑一次 | `TestWorkflowCalendarLiveMatchesPreview`、`TestWorkflowCalendarRecoveryDuringRepeatedHour` 等对照回拨后的计划与派发。真实本机 Standard 进程与 Chrome 桌面和窄屏确认三类计划跨进程补偿、时区回读、结束状态与检查点清理。[回归记录](workflows.md#本机回归) | 现场调度、设备时钟校正、多实例协调和多租户仲裁待验 |
| Node-RED 类可视化工作流 | 有界图节点和边、分支、脚本与引用、延迟、版本、暂停和恢复、单节点调试、隔离回放和自动触发。可用主配置 `workflow_set` 或独立文件 `workflow_set_file` 部署 | 工作流 Go/race 与本机 Standard Chromium 1366/390 px 实测连线、撤销重做、触发、并发恢复冲突、无效定义拒绝及恢复、正常重启与清理 | 部署来源转换需重启。通用语言沙箱、多实例协调和第三方 broker 需另验。[配置和权限](workflows.md) |
| Modbus TCP/RTU、串口、CAN 与 OPC UA 只读采集 | 可选 Python 工具支持四类来源，SocketCAN 为 Linux 原始 socket，OPC UA 匿名与证书加密会话可配置 | 14 类 fake/unit 测试与外置 AMQP/WebSocket 连接器通过。`collect.py` 可将限定字段、采样时效写入受控 JSON 或网关有界 HTTP 工作流 | 适配进程仍需单独部署。不同串口总线/CAN 设备与工业控制器仍待真机协议配置验证 |
| AI 抽帧、本地/远端模型、结果叠框和事件联动 | 独立外置推理适配器已实现受控周期 JPEG 抽样、响应校验、限流/退避、TTL 检测框和可选图触发 | `tools/telemetry/detect.py`、`internal/app/detections.go` 与 fake 模型/网关像素回归 | 需单独提供模型服务和映射配置，未附带目标检测模型，不将 fake 模型结果描述为 AI 准确率验证 |
| 模板中心和代码模板 | 13 个内置滤镜预设、场景基础模板及工作流脚本模板 | filters.js、editor-smoke.cjs、workflow-smoke | 预设显示输入输出编码及相对负载；跨版本兼容和按设备实测的容量估计待补 |

## 八、录像、诊断、资源治理和升级

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| doctor 自检、输出兼容性诊断 | 源码和文档已有 | internal/doctor、docs/operations.md、internal/quality | 需把浏览器/接收端不可观测边界和真实现场报告串起来 |
| 点播生命周期黑匣子 | status/playback 有界记录 INVITE、SDP、ACK、首帧、第二帧、持续写出、超时/回收与 RTP 时间线；工作台可[按需读取活动 TCP 连接](playback-timeline.md#按需-tcp-观察)，诊断支持脱敏快照 | `TestGBPlaybackTCPOnWire`、`internal/gb28181` playback tests、重复点播 4,800 次 soak，dialog/session release 断言通过 | 发送端不观测平台浏览器解码结果。接收端仍需独立观测连续渲染 |
| 有界环形日志、历史资源采样、故障快照 | 部分 | logging/status/resources | 长时间容量、TTL、导出和故障前后窗口需验收 |
| 截图 API、检测框截图 | 已实现部分 | internal/editor/snapshot.go、detections | 并发限额、素材/权限和低配资源成本待测 |
| 本地循环录像、事件录像、预录加后录 | 源码与配置已有 | internal/recording、recording tests、operations docs | 实际磁盘配额、事件关联、清理和长时资源待现场测 |
| MQTT 录像触发和 Webhook 告警 | 源码部分实现 | mqtt config、webhook client、operations docs | Webhook 已支持可选有界重试与稳定事件 ID，接收端负责幂等。有界补发和多目标结果见 v0.9.27-dev，完整审计待实现 |
| 资源中心和优先级降级 | 部分 | internal/app/resources*、status | 预览/AI/动画低优先降级、准入拒绝原因和长时趋势未完整 |
| 配置版本、diff、试运行、保存回滚与热应用 | 加密限量历史、严格模板校验和新增认证同源 `/api/rollback`，可报告saved/applied/restart_required | internal/editor/history.go、history_rollback_test.go、server.go；环境占位符原样和失败磁盘回退测试 | Web回滚按钮已接入；升级后二进制健康回滚与媒体真实播放健康判定仍需补 |
| 设备健康评分和分段诊断 | 有 quality/status 基础 | internal/quality、status | 需连接输入、平台、浏览器观测边界和事件时间线 |
| 多网卡出口选择 | 部分 | source RTSP listen/media IP、operations | 摄像机/SIP/RTP/RTSP 分网卡现场验证未完成 |
| pprof/详细日志/资源历史默认关闭且有界 | 设计记录 | architecture/logging | 需检查所有入口和退出路径的 TTL/容量/权限 |

## 九、安全、治理、平台和测试生态

| 侧聊要求 | 当前状态 | 证据 | 缺口与下一步 |
| --- | --- | --- | --- |
| 默认关闭、本机监听、认证、CSRF/CORS/限流与只读账号 | 默认关闭、Host/Origin、限流和同源写入已实现；可用独立登录文件启用只读监控账号 | server tests 与 editor-smoke 验证独立 editor/read-only bearer、只读 GET 白名单、拒绝保存/其他 POST、工作台隐藏编辑入口 | 当前 Windows 部署仅配置单一维护账号，未新增第二个现场账号 | RBAC 多角色、只读面板真实运行态与 HTTPS 证书轮换仍需完善 |
| 凭据引用、脱敏导出、原子保存、环境变量占位保留 | 已有基础 | config/load、editor server/history、secrets | 需逐入口检查 Web/API/YAML/诊断/方案包和日志 |
| 受限脚本沙箱和审计 | 受限 DSL 在进程内有固定语法、输入/时间预算与动作权限限制，执行历史不存业务载荷 | `internal/automation/workflow_script*` 与编辑器单节点调试/race tests | 编辑员可查最近 128 条已认证命令及 MQTT 入站，保留至多 24 小时。其他设备操作、跨进程审计、通用脚本进程沙箱及 CPU/cgroup 隔离待实现 |
| 配置签名、加密备份、SBOM、可复现构建 | 加密配置历史、原子写入、版本恢复已实现；18 个本机归档具版型专属 CycloneDX 1.5 模块 SBOM，自动验证 SHA/依赖引用/包内容 | editor rollback/restore tests、scripts/write-sbom.py、scripts/audit-packages.py 和本机 SHA256SUMS | 在线 Actions 结果、发布签名、可信构建身份和跨 runner 可复现性未验证 |
| QSV/VAAPI/NVENC/NVDEC/MPP/V4L2/VideoToolbox 探测 | 部分 | filter encoders、doctor ffmpeg tests | 各平台硬件真机和驱动兼容仍待验证 |
| ARM/ARMv7 基准和容量表 | 未完成 | CI 目标存在 | 需要真机或明确仿真边界、功耗和温升 |
| FreeRTOS/RTOS RTP 核心验证 | 有独立 C11 静态内存 PS/RTP 分片原型，不是完整网关或摄像采集程序 | prototype/freertos/ps_rtp.c、test_ps_rtp.c、README.md，CI严格C编译和主机测试 | 需板端端口适配、摄像机SDK、SIP/GB控制平面及目标板RAM/时延/功耗实测；不能称完整 FreeRTOS 网关已实现 |
| fake RTSP/SIP/RTP/浏览器/故障注入生态 | 部分丰富 | 多个 internal/* tests、browser smoke | 需要将测试场景保存、加速时间、网络断开、重复消息和多告警纳入可复用工具 |
| CI Standard/race/Lite/Lite-Web、浏览器 smoke | 已有流程 | .github/workflows/ci.yml、scripts smoke | 本轮新增前端和后端能力需确认 CI 全量纳入并记录产物 |

## 十、与现有文档的交叉结论

| 文档 | 已覆盖 | 本审计补充 |
| --- | --- | --- |
| docs/roadmap-and-acceptance.md | 总目标、性能约束、P0/P1/P2、场景/自动化/资源主清单 | 需要用本文件索引每个侧聊主题，避免路线有描述但没有证据路径 |
| docs/scene-director.md | Director合同、仲裁、素材导入/视频预览边界与当前缺口 | 已更新Chrome时间轴及素材导入/解码首帧证据；完整场景视频播放仍标缺口 |
| docs/acceptance-checklist.md | 核心媒体、Web、资源和场景验收表 | 已更新多时间偏移、复合画中画和虚拟通道源码/本机测试状态；仍需逐项维持部署、现场互操作和权限缺口的区分 |
| docs/architecture.md | 共享媒体、队列、性能、安全与探索原则 | 需要把每个新模块的常驻成本、每目标成本、峰值和回收证据落实到提交检查 |
| docs/operations.md | 部署、doctor、回滚、Web API、素材、MQTT、录像 | 需要重跑当前版本的包/部署/服务状态，不引用旧现场版本推断新能力 |
| docs/protocol-matrix.md | 协议编码/音频/封装边界 | 要继续以真实接收端证据区分代码支持和外部播放器兼容 |
| docs/verification.md | 已执行命令和本机测试记录 | 需要写入本轮最终完整Standard/race/Lite/Lite-Web/vet、两套Chrome smoke、18包、Windows服务与LAN输入帧检查的实际结果 |

## 交付前核对清单

- [ ] 逐项回看本文件，任何已实现都有源码入口和测试或部署证据。
- [ ] 任何 fake peer、fake browser、图片解码或 HTTP 200 结果都没有被写成现场互操作。
- [ ] Standard、Lite-Web、Lite 六平台产物、SHA-256、许可证、示例和凭据扫描已经记录。
- [ ] Windows 当前工作区版本已区分旧部署、已打包、已部署、已现场验证和外部待验证。
- [ ] 播放验收记录真实内容变化、首帧后持续输出、最长停顿、音画差、PTS/DTS、解码能力和连接回收。
- [ ] 性能验收记录 CPU、RSS/PrivateBytes、Go heap、runtime sys、GC、goroutine、句柄、线程、socket、FFmpeg 子进程、延迟和长期趋势。
- [ ] 新模块说明常驻成本、每目标成本、峰值、空闲回收、降级策略和隐私失败策略。
- [ ] Web 保存、应用、预览和运行时动作分开验证，凭据、环境变量引用和脱敏导出逐入口检查。
- [ ] 未实现的通用脚本进程沙箱、完整分角色审计、已提供模型权重、FreeRTOS 完整网关、多节点集中管理和发布签名没有被文档标为已完成。本机 SBOM 生成/审计已实现，在线可信发布仍待配置。MQTT/HTTP/WebSocket/RabbitMQ adapter、工业只读采集、视频图层素材音频/混音与工作流隔离回放已有代码与本机测试，接收端及现场仍需分别验证。

本文件用于持续维护。每次阶段开始、提交和停止前更新状态和证据，不能用侧聊摘要、旧部署截图或规划文字替代当前验证。
