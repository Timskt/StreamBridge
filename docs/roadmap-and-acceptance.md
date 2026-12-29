# StreamBridge 持续路线与验收清单

## v0.9.33-dev · 兼容预览选帧

共享预览切换后淘汰旧版本 JPEG。合成 H.264 / H.265 裸流按首帧时间选帧，1 与 25 fps 定向 race 通过。18 包已审计，Windows Standard 已部署。现场并发 Chrome 有一次约 1 秒间隔，详见验收记录，接收端 GB 链路待验。

## 共享预览热切换（源码）

共享 MJPEG 已按 Fanout 版本淘汰旧画面。源码定向 race、本机 Chrome 通过，现场仍为 v0.9.32-dev。

## v0.9.32-dev · 并发预览

同画面同画质共用 MJPEG 解码，连接与进程分列。定向 race 与本机双窗口合成视频通过。18 包通过审计，Windows Standard 已部署。现场 HTTP Chrome 双桌面共享一进程，手机与桌面分画质两进程，退出归零。GB 平台连续解码、长时资源趋势另验。

## v0.9.31-dev · 变量换绑和图片透明度（Windows Standard 已部署）

同 JSON 文件的变量换绑、编辑分组更名保留编码分支。换绑和 TTL 清屏已通过本机 RTSP 实际像素验证。修复图片淡入亮度偶发偏差，复测与开销见[验收记录](verification.md)。现场 v0.9.30-dev 运行 682 秒时 17049 帧，25 fps，工作集 27.84 MiB，堆 6.29 MiB，251 句柄、0 个 FFmpeg、目标已注册。

本机 Standard 和 race 各 25 包，Lite 与 Lite-Web race 各 20 包，vet、Chrome 桌面/手机/只读、18 个安装包 SHA-256、版本、SBOM 与凭据审计通过。现场情况见[验收记录](verification.md)。GitHub 推送后仍显示本地领先，远程复核出现 TLS 握手中断，待同步。

## 滤镜图构建分配优化（源码）

Linux amd64 i7-10700K，BenchmarkLayerKeyframeGraph，32 个 in_out 关键帧构建从 52474 ns、43587 B、467 次分配降到 23641 ns、33767 B、37 次分配。两帧从 47 降至 37 次分配，静态 11 次。局部数字缓冲按构图调用复用，编码运行时不保留。定向动画和关键帧 race 59 项通过。该基准只覆盖构图，不测逐帧吞吐。现场 v0.9.30-dev 包早于该改动。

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

已实现可选 Webhook 失败补发、重启遵守 Retry-After、错误后重试写盘及过期清理。资源页单列当前编码分支，折叠时显示实时排队深度并延迟构建详情。独立业务接收方及现场持续播放待验。

本文件保存用户与侧聊助手完整讨论形成的目标、设计方向、工程护栏和当前验收状态。以下为 2026-12-28 15:06 UTC 的历史快照，最新交付见下方增量。当前工作区 Standard 与 Standard race 各 25 个包、Lite race 与 Lite-Web race 各 20 个包通过，滤镜视觉组 26 项通过且无跳过，go vet、JavaScript 语法与 git diff --check 通过。真实 Chromium editor/director/digital-view/variables/workflow desktop/mobile smoke，以及 Gateway/FFmpeg/Chromium/fake RTSP 集成通过。当前源码重建的 18 个 Standard/Lite-Web/Lite 包 SHA256、SBOM 和文件审计通过。Windows Standard v0.9.0-dev 已部署，哈希与包内二进制一致，任务 Enabled/Running 且含 Boot trigger，Web 监听 0.0.0.0:18080，源 streaming 且 target-119 registered。Windows 31 次采样中前 25 次有效，末 6 次失败。真实平台网页播放器的持续解码/渲染、音画偏差和当前签名 FLV 播放地址仍待本轮接收端实测。Ubuntu 未部署。ARM/macOS 实机、低配设备容量基准、通用脚本沙箱、独立 RBAC、完整自由场景曲线、多节点和签名发布仍有缺口。素材目录认证删除入口仍拒绝删除被磁盘或运行配置引用的文件。

详细场景导演合同见[场景导演](scene-director.md)。实时滤镜回压和状态成本见[滤镜处理](filter-processing.md)。侧聊逐项交叉索引见[需求审计](sidebar-requirements-audit.md)。媒体协议证据见[验收清单](acceptance-checklist.md)、[架构说明](architecture.md)、[协议矩阵](protocol-matrix.md)和[测试记录](verification.md)。本文件记录跨阶段总目标和缺口。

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

## 资源采样开销（本地源码，现场 v0.9.21-dev 未包含）

资源中心共用一秒按需缓存。GC 次数与累计暂停通过 debug.ReadGCStats 读取，避免为工作台执行全量 ReadMemStats，首次读取保留一份有界暂停历史缓冲（64 位 Go 约 11 KiB）。Linux 使用 4 KiB 栈缓冲读取 smaps_rollup，超限省略私有内存值。三轮 Linux amd64 BenchmarkResourceStatus，刷新从 3376–3384 B/op、30 allocs/op 降到 807–818 B/op、22 allocs/op，耗时区间 174–183 µs 和 167–182 µs 有重叠。缓存命中约 35 ns、零分配。TestResourceStatusGCCounters 与资源定向 race 通过。此处测的是采样分配量，进程工作集和连续出帧另测。

## v0.9.21-dev · 局域网预览自适应

实时单画面 MJPEG 由浏览器按五个间隔检测持续积压，保留画布、遮罩草稿和重连次数，等待旧 reader 释放后再降档。手动选择优先。每个自动模式连接使用三个数值计数器，复用现有计时和帧头。Chrome editor-smoke 桌面、手机、只读通过，模拟延迟关闭、持续写阻塞、短突发和低帧率。TestDirectorBrowserAgainstLiveGateway 回环 H.264 相机与实际网关联调通过，浏览器 97 帧、最长间隔 1037 ms，监看恢复含中断最长 2300 ms，7 请求全部关闭，离开后处理器归零。并行滤镜 RTSP 303 个不同访问单元，最大间隔 937 ms。平台接收和长期资源待验。

Standard、race 各 25 包，Lite 和 Lite-Web race 各 20 包，vet 与 18 个安装包校验和、SBOM、凭据审计通过。Windows Standard 已更新，SHA256 638f016ca58efb1200ccaedbbf3ce0ca25f2e892f4966f2897b777f0fa7dc48d，开机任务运行，旧版备份存在，所有 IPv4 网卡监听，匿名 401，GB 119 注册成功。局域网 HTTP Chrome 首帧后各看 15 秒。1366 px 视口自动降至 480×270，首帧 1627 ms、46 帧、45 次变化，最长间隔含切换 2963 ms，末帧等待 28 ms，3 请求均关闭。390 px 视口首帧 1053 ms、62 帧、61 次变化，最长间隔 516 ms，末帧等待 70 ms，1 请求关闭。两端无页面错误和横向溢出。启动 120 秒后输入 2994 帧、RSS 30.24 MiB、堆 6.20 MiB、句柄 252、FFmpeg 0。桌面切换时的停顿仍需优化。

## v0.9.20-dev · Windows 现场

Standard 与 race 各 25 包，Lite、Lite-Web race 各 20 包，vet，桌面/移动/只读 Chrome 及 18 包校验和、SBOM、凭据审计通过。Windows Standard 哈希 7b64f8abe71b8d9be833e3f7b5d61511f796b441fc2c68e00b9009db8066180e，备份存在，开机任务启用并运行，监听所有 IPv4，匿名访问 401。启动 107 秒时输入 2674 帧、GB 119 已注册、RSS 28.25 MiB、堆 6.21 MiB、句柄 270、FFmpeg 0。

现场局域网 HTTP Chrome 首帧后观察 15 秒。独立 390 px 视口载入时自动选择 480×270，首帧 739 ms，60 帧、59 次变化、最长间隔 682 ms、末帧等待 206 ms。1366 px 视口默认 960×540，首帧 3092 ms，21 帧、20 次变化、最长间隔 2215 ms、末帧等待 433 ms。各自打开、关闭一次，无横向溢出。桌面高画质仍有卡顿，网络条件随时间变化，不能把差异全部归因于节省流量。GB 接收端、长时资源和弱网持续性仍待验。

## v0.9.20-dev · 兼容预览切换

本机 TestDirectorBrowserAgainstLiveGateway 复现切换时旧 FFmpeg 占用唯一名额导致 429。切换操作仅对首个请求收到的一秒释放提示补试一次。Chrome 监看账号在连续出画中切换两档，每次均验证至少 8 帧、5 次画面变化、遮罩像素和单个活动请求。7 次 HTTP 请求均结束，单次 RTSP 拉流，并行滤镜输出最大间隔 943 ms。测试源 320×180，分辨率上限由下方 720p 合成样本另测。

## 工作区 · 兼容预览节省流量

TestPreviewFrameSelection 以 1、5、8、25、60 fps 生成 720p 动态样本，两档分辨率、帧数与相邻画面变化通过。Chrome editor-smoke 桌面、移动和只读流程通过，检查切换后的 compact 请求。复用同一解码名额与滤镜链，降低缩放输出像素率和 JPEG 编码频率，输入解码仍按原尺寸。现场 v0.9.19-dev 尚未包含此开关，实际网络流量与等待时间差待测。GitHub 推送后远端核验超时。

## v0.9.19-dev · Windows 与局域网复测

Standard 与 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet、4 分钟 TestRepeatedPlayback、Chrome 桌面/手机/只读通过。18 包完成校验和、SBOM 与包审计。Windows Standard 实装哈希 4ced4360d673c32f6d4ff388d6cf2b3b31883b574433505c6312b3217c07e08b，启动任务运行且含开机触发，旧版备份存在，全部 IPv4 网卡监听，匿名访问 401，GB 119 已注册。

现场 Chrome 初测超时，放宽操作超时后，960×540 兼容预览首帧后各观察 15 秒。1366 px 视口首帧 869 ms、21 帧、20 次变化、最大间隔 1592 ms、末帧等待 25 ms。390 px 视口首帧 5349 ms、9 帧、8 次变化、最大间隔 3018 ms、末帧等待 644 ms。两次请求均关闭，资源基线交互通过，无横向溢出。启动 19 → 146 秒时，源帧数 473 → 3648，RSS 22.59 → 28.13 MiB，堆 2.90 → 3.57 MiB，句柄 215 → 259，FFmpeg 均为零。仍有显著卡顿，短测无法判定泄漏，GB 接收端待验。

## v0.9.19-dev · 实时预览解码器退出恢复

本机 TestDirectorBrowserAgainstLiveGateway 通过。回环 H.264 模拟相机、Go 网关、FFmpeg、Chrome 使用同一个 RTSP 输入。测试中主动结束窄屏监看请求的服务端上下文，保留 HTTP 完整结束边界。重连前后监看累计 50 → 62 帧，含重连最大间隔 2301 ms，恢复后连续变化并重新验证遮罩像素。三次预览请求全部结束，离开时处理器归零。并行 RTSP 输出 226 个不同访问单元，最大间隔 949 ms。平台播放器、真实编码切换和长时间弱网恢复仍待验证。

## 实时 MJPEG 中断恢复（本地源码）

Chrome editor-smoke 桌面模拟一次出帧后阻塞、第二次无首帧、第三次意外 EOF、第四次读取异常，使用真实计时检查 10 秒和 30 秒超时、1/2/4 秒退避、四次取消以及无重叠请求。另测遮罩草稿重发、恢复后像素变化、手动取消。桌面、移动和只读流程通过。模拟流独占 fetch 时暂停状态轮询，避免其他请求误计为预览。复用每秒检查，每次退避只持有一个定时器。现场仍运行 v0.9.18-dev，真实链路恢复待验。

## v0.9.18-dev · 资源采样联动查看

在资源监控页使用同一时间游标查看网关、滤镜与预览的历史读数。采样间隔超过 12 秒时标出中断次数，缺测指标留空。沿用每标签页 720 条上限，只引用已选样本，滑动时按图表数量更新读数和竖线。无新增服务器采集、历史存储或定时任务。scripts/editor-smoke.cjs 的 Chrome 桌面、移动与只读流程通过，覆盖键盘选择、缺测、刷新保留焦点、基线、回到实时及 320 px 横向溢出。Standard 编辑器 race 185 项通过。Lite race 首轮 TestReloadIsolationAndShutdown 误用 TCP 空闲端口启动 UDP，绑定冲突。改用 freeUDPPort 后该测试 race 100 轮通过，最终 Standard 与 Standard race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet 通过。18 包校验和、版本、SBOM 和凭据审计通过。Windows Standard 包内程序 SHA256 为 6c5906ef6af80c8bbc531eaa0a5da2ae4c340aba55880a83dd7fc72c079bde66。首次现场上传中断，已核实暂存文件前 14286848 字节和本地一致。续传前校验已上传段，完整 21002752 字节哈希一致后更新 Windows Standard。开机任务启用、监听全部 IPv4、匿名请求 401、GB 119 已注册。Chrome 桌面 15 秒 125 帧、124 次变化、最长帧间隔 389 ms。390 px 仅显示 24 帧，23 次变化，最长完整帧间隔 414 ms，末尾连续 12578 ms 未收到画面，管理连接同期超时。原因待查。运行 617 秒时输入 24.9 fps，RSS 29.99 MiB、265 句柄、预览 FFmpeg 已归零。现场时间游标操作仍待核实。

后续源码改动在兼容预览等待期间保留计数，连接中断和结束时单列至少 3 秒的末帧等待。本机 Chrome 桌面、移动与只读冒烟通过，包含单帧后断开、恢复和冻结对照。该改动尚未打包部署。

## v0.9.17-dev · Windows Standard 与预览复测

六平台三版本共 18 包校验和、SBOM 和凭据审计通过。Windows Standard SHA256 为 e6e6e3b3420bc16433261c1ac4945bdf6b8d003ad089a14a145bb74bc5259879，现场一致。开机任务启用且运行，备份存在，全部 IPv4 监听，匿名访问返回 401。输入从 74 帧增至 1449 帧，25 fps，GB 119 已注册。

局域网 HTTP Chrome 兼容预览 960×540，首帧后各观察 15 秒。1366 px 首帧 924 ms，77 帧、76 次变化，最长间隔 348 ms。390 px 首帧 1179 ms，70 帧、69 次变化，最长间隔 402 ms，该窗口前帧 HTTP 写出 277 ms，JPEG 读取 2 ms。关闭后 FFmpeg 归零，18 协程、5 个网络端点、RSS 26.66 MiB、私有内存 58.75 MiB。窄屏从资源详情进入，键盘标记基线，刷新后清除，横向溢出为零。长期资源增长和真实 GB 接收端解码待验。

本机 TestDirectorBrowserAgainstLiveGateway 检查模拟相机、遮罩、续期和到期恢复，RTSP 解码 243 个访问单元、237 种载荷，最长间隔 837 ms，离页预览处理归零。首轮 Standard race 的 TestDetectionsLivePixels 第三阶段超时，单跑六轮未复现。关键帧反馈也会改变 KeyframeEpoch，测试改为等待带框工作进程结束，主动插入反馈并检查像素，定向 race 五轮通过。原超时原因未确认。最终 Standard 与 Standard race 各 25 包、Lite 和 Lite-Web race 各 20 包、vet 通过。

## v0.9.17-dev · 实时预览管道超时

每个活跃解码器复用一个按需定时器，写入单个访问单元最多 5 秒，管道阻塞时取消 FFmpeg。TestMJPEGDecoderDeadlineSpansFragments 使用本机管道模拟 30 秒帧间等待、首片写入 4 秒、次片阻塞，检查总期限。8 项预览定向 race 各 5 轮、Standard 编辑器 race 185 项、Lite-Web 编辑器 race 119 项通过。现场慢管道和重开待验。

## v0.9.17-dev · MJPEG 预览分段计时

TestMJPEGDelayedDecoderReadIsNotHTTPBackpressure 注入 225 ms JPEG 正文读取延迟，转发间隔及读取均为 225 ms，写出为 0 ms。TestPreviewQueueTimingExpiresWithWindow 通过 PS 发布路径验证处理与排队耗时，下一空窗口清除旧值。7 项定向 race 各过 5 轮，Lite-Web 编辑器 race 118 项通过。本机 Chrome 桌面、移动和只读回归通过。现有 32 KiB 复制缓冲继续复用，每个预览增加固定计数器与一个复用读取器，无新增后台任务。Linux amd64 单核 BenchmarkPreviewMJPEG 每轮转发 32 个 64 KiB 合成载荷，计时拆分后复用响应头切片，三轮中位数从 1283 降至 1162 allocs/op，99993 降至 98056 B/op，耗时 1.250 → 1.263 ms。新版短测未复现旧版的 1510 ms 间隔，原因仍待长测。

## v0.9.16-dev · 录像积压与事件边界

TestBackloggedEventUsesArrivalOrder 在消费者启动前积压 11 帧、两次触发，校验事件在 180 ms 截止时只包含 0–160 ms 的 9 个视频 PES。测试模拟消费停顿，真实慢盘吞吐和极限队龄仍需实测。定向 race 两项各 100 次通过，录像包 race 三轮 24 项通过。Standard 和 race 各 25 包，Lite 与 Lite-Web race 各 20 包、vet 通过。六平台三版本共 18 包校验和、SBOM 与凭据审计通过。Windows Standard SHA256 为 69f19dffd15fe31d002535c07dffce31a955ff41f2b5f3c8e08c673ada8ab194。Windows Standard 已更新，哈希匹配，开机任务启用且运行，旧版备份存在，监听全部 IPv4，匿名请求返回 401。输入 25 fps，GB 119 已注册。桌面 Chrome 出现 1510 ms 的收帧间隔，需继续定位。平台端播放待验。

## v0.9.16-dev · 资源基线对比

资源监控页新增基线标记，复用当前标签页内已有的数值样本。手机上时间选择独占一行，基线与导出按钮并列。本机 Chrome editor-smoke 桌面、移动、只读回归通过，覆盖键盘标记、自动刷新保留焦点、RSS 增量、清除与重启重置。已打包并随 Windows Standard 更新，现场基线交互见 v0.9.17-dev。

## v0.9.15-dev Windows 资源采样

工作区增加 Windows 线程与本进程 TCP/UDP 端点计数，按需共享五秒缓存。TestWindowsProcessResourceEndpoints 在 Windows 独立测试进程中打开回环 TCP 和 UDP，连同 TestResourceStatusProcessCounters、TestOwnerRows 三项通过。Linux 本机资源定向 race、Chrome 桌面、移动、只读回归通过。Standard 和 Standard race 各 25 包、Lite 与 Lite-Web race 各 20 包以及 vet 通过。18 包校验和、SBOM、凭据审计通过。Windows Standard 实装哈希匹配，旧版备份存在，开机任务启用且运行，监听全部 IPv4，匿名访问返回 401，输入 25 fps，GB 119 已注册。桌面和窄屏 Chrome 局域网预览连续变化，关闭后 FFmpeg 归零。平台端解码和长期资源趋势仍待验证。

## v0.9.14-dev 场景与自动化

场景工作区支持手机点选多层、选择全部动画轨道、批量平移与对齐播放头。Chrome director-smoke 覆盖双轨调整、越界整批拒绝、锁定、撤销重做、手机多选和离开后读者归零。操作仅改变草稿的轨道开始时间。

### MQTT 客户端细粒度授权

Standard 支持每客户端 workflow_account。绑定后只接收明确授权的工作流主题，执行前按同一图版本核对变量、场景和录像权限。详见 workflows.md。TestMQTTWorkflowBrokerToWebAndTTL 验证本机两种订阅模式、变量精度和过期，TestMQTTWorkflowAccountRechecksDestination 验证图改版后重新授权。定向 race 和 Chrome 1366/390 px 工作流、双客户端保存与重新载入通过。18 包 SHA256、SBOM、凭据审计通过，Windows Standard 已部署。现场 MQTT 业务授权和场景修改未实测。

## v0.9.13-dev 关键帧反馈恢复

启用反馈后，网关在仍有订阅并持续收到视频包时按连接合并 PLI/FIR，每秒最多一次，每轮至多三次。FIR 重传沿用原序号，关键帧成功发布后停止重试。等待中的新订阅共用剩余次数，连续视频缺口只触发一轮输入恢复。复用视频回调，无新增常驻任务、定时器或帧缓存。本机 TestKeyframeFeedbackLossAndRecovery 使用 TCP fake RTSP 验证重试上限、重新触发和恢复停发，TestKeyframeRequestCoalescing 模拟 64 次订阅代次变化与连续丢包，TestKeyframe 系列 race 通过。每路源新增三个原子计数器（24 字节），工作台和 Prometheus 公开重试、提交失败及用满三次请求的轮数。相机响应与平台播放待验。

本机通过四套 Go 测试、vet、28 项视觉组和 Chrome 桌面、手机、只读回归。18 包校验和、SBOM、凭据审计通过。Windows Standard 已更新，任务、自启动、认证和 GB 注册正常，LAN HTTP 两种宽度预览各 121 帧、120 次变化。现场 GB 接收端连续播放、相机反馈和长期基线仍待验。详见 verification.md。

## v0.9.12-dev 低帧率与资源监控

Standard 与 race 各 25 个包，Lite 和 Lite-Web race 各 20 个包、vet、Chrome 编辑器、场景、数字视角、变量与工作流回归通过。六平台三版本 18 个包的校验和、SBOM、凭据审计通过。Windows Standard 实装哈希与包内一致，旧版备份存在。启动任务已启用且运行，全 IPv4 监听，匿名请求 401，注册正常，输入从 49 增至 2924 帧。局域网 HTTP Chrome 390 px 预览 121 帧、120 次变化，首帧 1230 ms、最长间隔 247 ms，关闭后 FFmpeg 数量回到零。运行 25 秒与 117 秒时网关 RSS 20.79 / 25.52 MiB，句柄 208 / 246，需继续观察空闲回落。平台接收端播放仍待验证。

本机通过滤镜分帧输入、单帧等待、预测帧时间戳、分支筛选、资源趋势画布缩减及视觉回归。现场部署与平台解码分开验收。持续跟踪热切换间隔、长期工作集和多平台 FFmpeg 兼容性。

## v0.9.11-dev 资源趋势与历史回放

直播与历史 MJPEG 进程单列 CPU 和工作集，历史回放与下载复用 PS 池。真实 Chromium、本地合成 RTSP、FFmpeg 联调核对进程退出、遮罩与热切换，场景切换最长间隔 1.504 秒仍需优化。18 包通过校验，Windows Standard 已部署，场景切换与长期资源趋势仍待复测。

工作台按 5、15、60 分钟查看及导出资源采样，显示首尾差，刷新复用画布。本机 Chrome 桌面、移动和只读测试通过。现场网络恢复后已安装 v0.9.11-dev，Chrome 兼容预览持续变化，解码器计数与现场 FFmpeg 进程均从 1 回到 0。

## v0.9.10-dev 解码管道诊断

兼容直播预览按 JPEG 转发窗口统计送帧、写管道耗时和关键帧大小。18 包校验通过，Windows Standard 已部署。现场局域网 Chrome 桌面与窄屏预览最长间隔 328 / 333 ms，关闭后 FFmpeg 归零。平台端连续解码、此前超秒停顿和长时资源趋势仍待复核。详见 verification.md。

## v0.9.9-dev LAN 预览诊断

兼容预览增加最长绘制间隔对应的网关间隔、上一帧写出、浏览器收帧间隔与解码绘制耗时。修复大帧 PES 切片容量跨帧复用。固定和恢复原画时重置计时，跳过暂停前尚未完成解码的旧帧。18 包已校验，Windows Standard 已部署。两轮桌面及窄屏实测最长间隔 313–368 ms，网关转发间隔与浏览器收帧间隔相差至多 1 ms。此前超秒停顿未复现，仍需长测。

## v0.9.8-dev 图层缩放和点播时间线

源码增加逐对话 PS 处理、排队、写出延迟和最长间隔同帧数据。滤镜与导演支持显式缩小画面，13 个预设含 720p 降噪去雾。单核 4K 合成素材对照、26 项视觉组、Chrome 桌面和窄屏已通过。现场配置需按画质、遮罩选取图层。18 包已审计，Windows Standard 已部署。现场 LAN 预览有间歇长帧，详见 verification.md。GB 接收端连续解码待验。

## v0.9.7-dev 大画幅实时滤镜

4K 首次启动即具备负载选帧，本机单核 4K 遮罩加锐化三轮输入零溢出，详见 verification.md。18 包审计通过，Windows Standard 已部署，Chrome 桌面与窄屏预览持续变化。两次现场 TCP 点播最大写帧间隔为 161 和 172 ms，零队列溢出。第二次起播等关键帧 1975 ms。平台解码仍待确认。后续源码增加逐次点播分段耗时和最长间隔后的帧诊断，尚未打包部署。

## v0.9.6-dev 源码增量

已实现服务账号按工作流与场景模式双重授权，资源页增加输入积压、分支延迟、自适应选帧和 GC 区间停顿。本机全套 Go、浏览器和 18 包审计通过，Windows Standard 已更新。现场发现编码队龄超限一次，GB 最大写帧间隔 1090 ms，待优化和接收端实测。详见 verification.md。

## v0.9.5-dev 现场复核与源码增量

19:25 UTC 已更新 Windows Standard 并通过哈希、自启动任务、匿名拒绝、注册、输入帧增长、Chrome 桌面和窄屏局域网预览及回收检查，详见 verification.md。平台播放和长时资源仍待验证。后续源码增加服务账号工作流目标预编译与防抖重配测试，尚未打入该现场包。

## v0.9.5-dev 增量

Standard 服务账号按变量键、工作流和事件录像源授权。监控采样阶段固定目标帧率，虚拟通道及嵌套目标纳入诊断脱敏。多租户、录像文件读取权限、通用脚本进程隔离、场景过渡和真实接收端仍需推进。

## v0.9.4-dev 增量

已实现按原画、滤镜分支和虚拟通道精确授权的监看账号。状态查询只读相应分支计数器，预览按需复用编码器。Chrome 实测切换账号、持续变化画面、截图遮罩和锁定回收。录像、工作流和变量的细分写权限仍待实现。18 个包已校验，现场更新待连接恢复。详见 verification.md。

## v0.9.3-dev 增量

Standard、Lite、Lite-Web 共 18 份包的校验和、SBOM、程序版本和凭据审计通过。Windows Standard 包内 exe SHA-256 为 6887f3eaa2fff4ea491cd11bc6e2c284f416664f4016e16abe49853458665aac。现场 SSH 与 HTTP 超时，最后确认的安装版为 v0.9.2-dev。v0.9.3-dev 需要现场更新和连续点播复测。

新增滤镜首帧阶段计时与短期过载记忆。现场 v0.9.2-dev 的 4K H.264 输入存在 AU 队龄溢出，PS 队列同时无溢出。以本机过期注入和 4K Main10 编解码验证恢复路径，现场复测单独记录。v0.9.2-dev 对应提交 71f7473 已推送并核对远端 HEAD。

## v0.9.2-dev 增量

18 个包完成校验。Windows Standard 已更新，启动任务、工作台认证和静态文件、输入及目标注册已核验。Chrome 通过现场 LAN HTTP 原画预览，1366 / 390 px 各连续观察 15 秒，最长绘制间隔 280 / 338 ms，两次停止后连接回收。采样方法、结果与接收端缺口见 [验收记录](verification.md)。

局域网 MJPEG 完整帧立即绘制、输入低帧率选帧、最长间隔与等待提示、资源页子进程趋势与数值导出、巡航到期刷新、Webhook 事件标识和可选重试均已实现。回归与交付状态见 verification.md。历史版本 v0.9.1-dev 的提交 c1a9910 已确认推至 GitHub。现场滤镜处理队列溢出、真实 GB 接收端播放和长期资源趋势继续跟踪。

## v0.9.1-dev 增量

草稿预览让位、资源分支明细和独立队列折叠已通过本机定向 race 与 Chromium 桌面、手机、只读账号回归。工作台截图采用合成状态。现场 v0.9.0-dev 有效采样见 verification.md。新增图层定位、键盘操作和 MJPEG 缓冲复用。修复巡航验收读到 window.name 的问题，真实 Chrome 与本地合成 RTSP 三轮通过，最长浏览器绘制间隔 1.1 秒。18 份包通过审计，Windows Standard 已部署 v0.9.1-dev，认证、开机任务、全网卡监听、输入帧增长与注册已复核。本机 4800 次点播后 FD 10 → 10。平台端连续播放和工作集长期趋势待核验。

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
| 首帧后卡住、回跳和随机 GOP 入会 | 历史 Windows v0.8.2-dev 输入为 H.264 3840×2160、25 fps。此前 v0.8.9-dev 现场也核对为 H.264 4K | 旧现场 LAN HTTP 预览 130 帧、7 次变化，最大显示间隔 458 ms；4 次历史 GB sender 调用 ACK 至首帧 522–2456 ms，每次写出 188–205 帧，最大写出间隔约 2.1 s。当前 FLV 短样本解码 50 帧且哈希各异 | 真实平台播放器的连续渲染、A/V 和最长停帧仍待观察 |
| RTP 丢包恢复 | 有按 SSRC/序号缺口处理的代码和回归 | 注入 G.711 丢包和视频丢包。音频丢包不触发视频关键帧等待，视频丢包后用携带 SPS/PPS 或 VPS/SPS/PPS 的随机访问帧恢复 |
| 背压和关键帧预算 | 默认每目标队列 2048 KiB / 500 ms / 64 帧，AU 上限 8 MiB；每队列只额外保留一个达预算随机访问帧，普通预测帧不获额外预算；超限 AU 在分片累计和解码后两处拒绝，并等待随机访问帧恢复 | 精确预算/单个额外 IDR/预测帧/最大 AU/fanout recovery tests，队列 race 连续 10 轮；最终 `BenchmarkBoundedAccessUnitFanout` 为 0 allocs/op、287–298 ns/op | 真实设备无队列告警的旧版本样本 | 延迟 ACK、4K VBR 突发、大 IDR、超限拒绝和恢复的现场趋势 |
| 主备 RTSP 切换 | fake RTSP 覆盖主路故障切备用、主路恢复的 DESCRIBE 探测、回切随机访问/Discontinuity、`using_backup`、探测尝试/失败/最近成功状态与 PS/状态 PTS 单调。探测每 30 秒默认一次，只发 DESCRIBE，不建立第二路 PLAY | `go test -race -count=5 -run '^TestRTSPSource(ReturnsToRecoveredPrimary|FailsOverDuringPlaybackWithoutResettingTimeline|SwitchesToConfiguredBackup)$' ./internal/source` 通过。配置默认/上限、工作台编辑和状态卡片已实现 | 主路 DESCRIBE 恢复但 PLAY/视频失败后的现场切换、分辨率变化遮罩/编码和真实相机仍需单独验证 |
| 高低负载媒体样本 | 本机已有 H.264/H.265、随机 GOP、弱网、重连及实际解码路径。合成 H.265 Main10 4K 输入转码 H.264 720p25 通过 4 秒连续性验收 | `TestMain10Live`：合成输入 14.01 Mbit/s、最大 AU 174 KiB；输出 97/100 帧（2.68 Mbit/s）、G.711U 193/200 包；首帧 159 ms、最大帧间隔 104 ms、延迟 256 ms、最大 A/V PTS 差 60 ms、97 个输出帧哈希不同 | 同一摄像机输入/平台接收端证据待现场。缺低帧率长 GOP、4K 高码率 VBR 突发、分辨率切换与 B 帧的同版本统一 soak、弱网停帧上限与外部解码结果 |
| Windows 资源回归 | v0.8.1-dev 现场空闲趋势采样完成 31 个点、30 分钟、0 次采样错误 | 旧版 WorkingSet/PrivateBytes/heap/runtime/handles/goroutine 见现场样本；另有最终源码后 Linux fake SIP/RTP 30 分钟、36,000 通 soak，运行峰值 heap 5,275 KiB、runtime sys 29,142 KiB、RSS 26,752 KiB、handles 10、goroutines 6，timer settle 后 heap 1,264 KiB，关停后 heap 1,233 KiB/handles 9/goroutines 2/fd 10→10 | 新版 Windows 组合预览/点播/滤镜 soak 尚未执行。Linux fake media 不代表 Windows/摄像机；各内存值不可相加 |
| Windows 自动回滚路径匹配 | 代码已规范化 SCM 二进制路径大小写、斜杠及设备前缀，Windows 文件系统路径测试在本机 OS-independent cases 覆盖 | 全量 race 与 Windows amd64 交叉编译 | 本轮更新采用保留旧二进制的原子文件替换并核新版本，自启动任务保持启用 | GitHub Windows runner 的 OS-specific updater service test 仍待 Actions 执行 |
| 点播黑匣子 | 状态、日志和诊断已有部分能力 | 每次点播按 INVITE、SDP、ACK、等待 IDR、首帧写出、持续输出和回收计时，标明接收端解码不可由发送端观测。低频冻结检测与环形历史必须有界并脱敏 |
| 浏览器完整播放 | Windows v0.8.9-dev 已部署，用户提供的 FLV 端点返回 H.264 Main 3840×2160、25 fps | 8 MiB 有限样本经 FFmpeg 解码 50 帧且哈希均不同。Chrome 直接打开 FLV 会下载文件，没有创建 video 元素 | 平台网页播放器能否持续解封装、解码和显示仍待实测 |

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
| 模板与分配 | 有 13 个内置用途预设，覆盖清晰增强、色彩、画面方向、水印、动态数据、隐私遮挡、低码率；预设只创建草稿副本，不自动改目标 | 真实 DOM smoke 逐一核对五个新增模板选择、详细说明和不修改现有配置；底层 filter visual 覆盖 sharpen/denoise/dehaze/eq/hflip/image 等实际像素 | 模板资源估算仍是相对开销说明；模板版本/兼容接收端自动分析和多目标批量分配仍需继续 |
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
| 变量中心与动态图层 | Standard 的 Web、认证 API、工作流共用三个固定命名空间 web、camera、business。支持精确整数、CAS、原子递增、TTL、按前缀查键、按命名空间观察变更。JSON 文字层可绑定任一命名空间，每个文件使用一个变量和固定 value 字段。叠字到期和有限重试共享一个按需定时器 | Go race 和 Chrome 桌面/手机回归覆盖大整数、权限、共享容量、写入与到期通知、拖动工作流、请求取消、XSS 文本和工作流写入。可选私有快照恢复修订及绝对 TTL，观察历史跨重启重新开始。按需绑定测试覆盖素材清理、重试、重绑和退出。自定义命名空间、按租户/设备授权、持久化事件历史与原生 MQ 变量写入待实现 |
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

中文文档覆盖快速上手、配置、平台部署、自启动、升级恢复、单路输入与 PS/AU 共享扇出、协议音轨限制、滤镜素材、低配调优和排障。Windows Standard v0.9.0-dev 部署时二进制哈希与归档一致；现场未创建第二个只读码文件。Web 保持全网卡绑定，自启动计划任务 Enabled/Running。Ubuntu 未部署。本轮开发起点为本地 origin/main 跟踪提交 45a5033，远端推送记录单独核验。Windows 当前认证 Web 地址为 http://10.126.126.11:18080/。登录码只保存在受限登录文件中。

## 2026-12-28 集成进度

- 网关进程 CPU、资源趋势、来源与点播队列、共享滤镜进程视图进入本轮源码。Chromium 模拟状态、网关进程采样和本地实际 FFmpeg 编码分支集成通过，场景操作期间最大间隔 1.805 s。重新打包和部署待验。旧版现场 41 次采样和输出间隔见[验证记录](verification.md)。
- 外部文件成功热加载后通知工作台刷新变量素材。绑定变量的文件拒绝直接叠字覆盖。定向 race 已覆盖热加载、别名冲突、部分写入失败与恢复。
- FFmpeg live 处理分支新增解码后自适应选帧，发生视频队列丢帧或首次两秒写入超时后启用，并再次请求随机访问帧。固定配置限帧保持原义，音频时间线和遮罩处理顺序不变。处理状态已供资源页和拓扑查询，系统指标按需一秒缓存。正常逐帧写入改用处理 worker 复用的超时定时器。单次合成 H.264/H.265 含 B 帧和遮罩测试覆盖恢复。全量桌面/手机浏览器复测、安装包、跨平台版本及 Windows 更新按独立验收继续记录。
- MQTT 工作流 handler 支持服务重绑，旧生命周期的清理函数不会关闭已释放的就绪通道或卸载新 handler。TestMQTTWorkflowRebind 已加入全量 race。

## v0.9.0-dev 阶段快照

| 领域 | 源码 | 本机/浏览器 | 包/部署/现场 |
| --- | --- | --- | --- |
| 核心 RTSP/GB/SIP/PS | 当前 Windows Standard v0.9.0-dev，配置保留 H.264 4K 输入和 target-119 | 部署后源持续 streaming、约 25 fps、目标 registered；当前会话 0 | 平台网页的连续浏览器渲染、长时 sender gap 和真实音画同步仍待验证 |
| H.264/H.265/G.711/SRT/WHIP | 能力和文案覆盖主要组合 | fake peer 覆盖见协议矩阵和测试记录 | 真实平台、浏览器、SRT 接收端和 WHIP/NAT 待测 |
| LAN Web 预览 | WebCodecs 与 MJPEG fallback 已部署于 v0.9.0-dev，监听 0.0.0.0:18080 | 本机真实 DOM 桌面/手机 smoke 通过；部署后根页面 HTTP 200、匿名状态 401、认证状态查询成功 | 地址是 http://10.126.126.11:18080/。直接 FLV URL 会由 Chrome 下载。平台网页播放器的登录态与连续渲染仍待验证 |
| 滤镜/热更新/Director | 有层编辑、热更新、素材音频、alert、calendar schedule、全幅图片/视频、共享动画轨道、动画相位连续、自适应选帧、12 个滤镜用途预设、图片变换、裁剪平移和数字视角面板 | Standard/race 解码验证像素、PTS/DTS、恢复和遮罩；Chromium 多页面 desktop/mobile smoke 通过。Windows 实际处理分支曾输出 247 帧后空闲回收 | v0.9.0-dev 已部署。活动 FFmpeg 进程峰值工作集约 260 MiB，现场接收端连续解码与滤镜压力仍待测 |
| 拼接音轨 | `audio_source` 选择一路 8 kHz mono G.711 A/U；未设则静音，不混音 | `TestLiveMixedGrid`、默认静音、音频PTS基准、PS同步、重连恢复、缓冲所有权和乱序丢弃测试 | 最新源码未部署现场。fake mux/reader 不证明接收端音画互操作 | 真实 GB/RTP 与 RTSP 客户端音画、音频断流和长期同步待验证 |
| 媒体资产目录 | Standard 认证 list/probe/content/import/delete API 已实现并打入 v0.8.9-dev | PNG/JPEG/TXT/JSON/字体、MP4/MKV/TS、symlink/path、probe 限额、Range/HEAD、原子导入和引用保护删除测试通过；Chrome 编辑闭环通过 | 新版已部署，现场未导入素材；Windows ffprobe 和素材输出未单独测量 | Windows FFmpeg 子进程峰值和现场输出素材验收 |
| 日历定时 | include_dates/exclude_dates 与星期并集/排除、跨午夜开始日语义和 IANA DST 已实现 | config/app race 覆盖无效/重复/冲突日期、跨午夜、Spring gap/Fall repeat；Chrome schedule 表单通过 | v0.8.9-dev 已部署；现场真实节假日/系统时区和注册周期尚待测 | 日期计划持久化与数据库日历同步无接口，复杂补执行策略待定义和测试 |
| 数字视角与巡航 | 输出选择器支持 GB/RTSP/SRT/WHIP 或 source#channel 虚拟通道，支持 5–3600 秒浏览器巡航 | digital-view-smoke 覆盖原画/共享/独立输出、虚拟通道绑定隔离、保存/应用门控、调用/巡航/取消；app tests 覆盖虚拟 branch Director 调用 | v0.8.9-dev 已部署，现场未调用 | 独立数字视角 schema/资源库、持久巡航、历史截图/偏移未实现；新增分支另占滤镜资源。物理 ONVIF 完全分离 |
| 变量 | 本轮源码含三个固定命名空间、API/Web 工作流共享、变更观察和原子快照 | Go 定向 race 和本机 Chromium 桌面/手机测试覆盖 CAS、int64、TTL、XSS 文本、取消观察与 HTTP 工作流联动 | 新增多命名空间和变更观察的打包、部署与现场操作按本轮发布记录单独核对 | 自定义命名空间、租户权限、持久化事件历史和原生 MQ 变量写入 |
| 主题与Logo | schema、品牌名/色/主题和登录页与工作台 Logo 编辑源码已打包并部署 | Chromium desktop/mobile smoke 验证上传/选择/预览/保存与重载，设置页可见工作台 Logo 与登录页 Logo 控件 | v0.8.9-dev 工作台提供品牌与外观页面；现场品牌配置未修改 | 现场 Logo 素材、对比度和辅助功能验收 |
| PTS、停帧和 Windows RSS | UI 区分扩展视频 PTS 和连接时长并解释 32 位外发回绕；Windows 网关和滤镜子进程采样已部署 | 本机媒体 fake tests 与像素验收通过；实际摄像机输入保持 streaming，活动滤镜分支 CPU/RSS/帧数可查询 | v0.9.0-dev 24 分钟有效记录，末 6 次缺测；真实接收端回跳和长期卡顿待核验 |
| Actions 和交付包 | CI/打包脚本覆盖六平台 Standard/Lite-Web/Lite | 当前源码 18 个无 CGO 包、SHA-256、文件清单、SBOM 和秘密特征扫描通过；详见 verification.md | Windows Standard v0.9.0-dev 已部署；Actions 在线执行、ARM/FreeRTOS 实机和发布签名待验证 |
| 工业、工作流、AI、FreeRTOS、多节点 | 有需求及部分独立方向，需按模块证明 | 不以讨论或旧摘要标成当前集成完成 | 单项状态未证实 |

素材 API 的本机结果覆盖有界导入、目录/元数据、图片读取、单 Range 视频读取和有引用保护的删除。Chrome smoke 已对本地合成 H.264 MP4 解码首帧并确认退出编辑器会释放播放器；这仍不能证明网关场景视频播放、音轨混合或真实输出接收端支持。

## 每阶段结束

1. 按本文件、场景专项、协议矩阵和测试记录逐项核对状态。
2. 运行相关 Standard、race、Lite、Lite-Web、浏览器和跨架构检查，并检查 git diff --check。
3. 抽查安装包无凭据，配置示例使用安全占位符。
4. 媒体持续变化、最长停顿、连接回收、隐私遮罩及资源趋势没有证据时继续标待验证。
5. 写清下一项可执行工作并继续推进，不以完成单一模块结束全清单。
