# StreamBridge 0.7.4-dev 验收记录与复测

本页数据来自 Linux amd64 本机模拟，使用独立的 RTSP、SIP、RTP、HTTP/ONVIF 和数据源端点。解码和像素检查使用本机 FFmpeg。设备、平台转封装、播放器和网络分别影响最终画面。现场部署时按实际设备重新采集同一段的来源、发送和渲染记录。[现场排障](operations.md) · [协议矩阵](protocol-matrix.md)

## 点播连续性

| 检查项 | 样本和结果 |
| --- | --- |
| GOP 中途加入 | H.264 Main 1280×960，25 fps，GOP 50，G.711 A-law。每轮 5 通主动 TCP、3 通 UDP，选取 8 个 GOP 偏移，ACK 延迟约 40–1,000 ms，连续两轮。16 通全部从带 PSM、SPS、PPS 的随机访问帧开始。 |
| 首帧与后续画面 | 从发出 ACK 到收全首个 IDR 约 40–1,881 ms。每通 60 帧，960 帧全部按顺序匹配参考画面，相邻帧都有变化，首帧后停帧 0/16。两轮最长收帧间隔分别为 42.38 和 40.80 ms。覆盖跨 RTP 时间戳回绕、快速 BYE/重开和 2xx 重发。 |
| 快速断开 | 同一个 UDP 监听口按到达顺序确认已接受对话的 ACK。连续发送两份 ACK 紧接 BYE，轮换复用或更换 Via 分支，每轮 32 通，确认计数和时间线通过 30 轮竞态检查。Lite 版重复点播另测 200 轮，每轮 24 通。错序号和完全未收到 ACK 的超时在时间线上可区分。 |
| 独立恢复 | 20 轮竞态测试覆盖音频单独丢包、视频丢包和序号回绕、SSRC 切换、乱序、重复包、PLI、延迟 ACK、TCP 阻塞及空闲回收。慢端单独丢弃旧数据并等新关键帧。未完成的写入不计完整帧。 |
| 收尾竞争 | 接收端读完最后一包立刻断开，曾出现总写出 3 帧而逐次记录只保留 2 帧。关闭先中断 I/O，再等待当前写入结果记账。固定时序回归、循环点播和阻塞写入并行检查通过 100 轮。 |
| 4K 转码 | 3840×2160 HEVC Main10，25 fps，14.01 Mbit/s，最大 AU 174 KiB。libx264 输出 720p25，2.68 Mbit/s。4 秒实时窗口内收到 97/100 帧、193/200 个 G.711 μ-law 包。首帧 152.42 ms，最长间隔 48.59 ms，最大处理延迟 217.01 ms，音视频时间戳最大差 40 ms。窗口截至输入结束，尾部尚未全部排空。 |

`TestDecodedPlayback` 从编码单元进入网关，在回环套接字收集 RTP 后，对 PS 解码并比较每帧内容。测试中间的 ACK 等待与 IDR 等待单独计时。4K 转码测试从编码单元进入处理分支。另有包含 RTSP 拉流的双输出测量如下。历史测试覆盖低帧率、长 GOP、含 B 帧、分辨率变化、4K VBR 与慢接收端，按页面内的版本和采样方法解读。[历史结果与边界](architecture.md#缓冲复用与弱网实测)

## 低配资源与容量

Intel Core i7-10700K，Go 1.27.5，`CGO_ENABLED=0`，`GOMAXPROCS=2`。H.264 Main 720p25 约 3.07 Mbit/s，RTSP/TCP，两个 GB 目标通过 SIP/UDP 点播 RTP/UDP。每组一个 RTSP PLAY，两个输出各 200 帧。每帧两份 PS 载荷和时间戳一致，四组各解码其中一份，共 800 帧匹配。单核满载为 100%，只采网关进程。每组约 8 秒，RSS 为间隔采样，预览使用一个持续读取的 HTTP 客户端。

| 运行方式 | 单核 CPU | 平均 RSS | 采样峰值 RSS | 最长收帧间隔 |
| --- | ---: | ---: | ---: | ---: |
| Standard，Web 关闭 | 0.46% | 18.32 MiB | 19.38 MiB | 40.91 ms |
| Standard，Web 开启 | 0.58% | 18.52 MiB | 19.25 MiB | 41.38 ms |
| Standard，Web 加预览 | 0.69% | 18.89 MiB | 19.38 MiB | 41.02 ms |
| Lite | 0.58% | 14.10 MiB | 14.75 MiB | 42.05 ms |

小样本受调度、内存回收影响。以上为本轮开发版的原画短测。FFmpeg、浏览器、模拟相机与接收端另计。部署预算还要计入 OS、连接缓冲、录像环形区、每个不同模板的编码器及超预算大帧。工作台资源预设是起始参数，Go 内存软预算允许短时超出。[CPU 限制与排队](cpu.md)

| 资源模式 | Go 内存软预算 | 最大并行度 | 标准版编码并发 |
| --- | ---: | ---: | ---: |
| 极简 | 64 MiB | 1 | 1 |
| 节能 | 128 MiB | 2 | 1 |
| 均衡 | 256 MiB | 4 | 2 |
| 高性能 | 运行时默认 | 运行时默认 | 无数量上限 |
| 自定义 | 按实测填写 | 按实测填写 | 按实测填写 |

- **PS 封装**。单线程每轮 25 帧视频加 50 个音频单元，两个订阅立即释放，三次取中位数。H.264/A-law 约 100.23 µs，H.265/μ-law 约 51.57 µs，均为 0 allocs/op。首次扩容、同档并发耗尽和大于 512 KiB 的帧仍有分配。
- **反复点播**。单会话上限，每秒 20 通，UDP + BYE、TCP + BYE、TCP 直接关闭各 1,600 通。4 分钟共 4,800 通，逐通检查 3 帧序号、媒体载荷、订阅、端口和回收。最后一轮 GC 后存活堆 5,049 KiB，等 SIP 事务定时器 33 秒后 1,044 KiB，管理器退出后 1,023 KiB。文件描述符 10 → 10，goroutine 6 → 6 → 2。此窗口未见持续累积，长时间运行需另测。
- **ARM 容量复测**。Linux arm64 和 ARMv7 为交叉构建。实际设备可依次设置 1、2、4 路输入，每源先 1 再 2 个目标，逐档记录运行 15 分钟后的峰值 RSS、CPU、句柄、编码排队、队列溢出和收端最大间隔。纯转发上行载荷约为每路码率乘其同时点播数，另预留协议和关键帧突发余量。硬件容量需要该板和目标码流的实测。
- **FreeRTOS**。独立 C11 分包原型在 x86-64 主机上用 1,412 字节共享工作区分发 8 MiB 输入，逐字节检查 5,992 个 RTP 包。每目标的队列、OS 栈、网络和输入数据需另计。原型输入为完整 PS 帧，真板协议栈和 RTSP、SIP 适配尚待验证。[原型与内存表](https://github.com/Timskt/StreamBridge/tree/main/prototype/freertos)

## 滤镜与工作台覆盖表

用固定图样的四角亮度、中心纹理、噪声区和带透明通道的图片检查实际解码像素。`TestLayerVisuals` 共 18 个子项，逐个检查输出帧数、随机访问起点和时间戳。颜色和几何检查使用解码后的取样点，连续变化、检测框到期和隐私恢复另用多帧序列。实际拍摄场景的画质仍受光照、噪声、镜头与编码器影响。

| 操作或图层 | 覆盖方法与本机结果 |
| --- | --- |
| `text` | 静态中文、外部 .txt、TTC 字体、字号、半透明和全透明。动态中文 44 帧连续，字形像素从 216 变为 1,177。 |
| `clock` | 位置、字号、透明度及跨秒变化通过。 |
| `image` | 右下锚点、50% 透明度叠加 PNG，分别核对实色和透明区域。 |
| `mask` | 旋转后居中和右下百分比定位，遮罩内外分别取样。拒绝半透明遮罩。缩小画幅导致遮罩越界时停止真实画面，黑帧占位和恢复通过。 |
| `box` | 半透明边框及内部亮度、零透明度。外部框出现、过期、清除时永久遮罩仍生效。事件接口返回标注 JPEG，检查边线与黑色遮罩像素。 |
| `mosaic`、`blur` | 检查区域内纹理差异降低和区域外像素保持。本轮测试图局部对比度指标从 31,680 降至 0 和 522。 |
| `eq` | 亮度、对比度和饱和度组合，检查亮暗区域及去色后的色度。 |
| `rotate`、`hflip`、`vflip` | 顺时针 90°、180°、270° 和水平、垂直镜像，按输出尺寸及四角顺序验证。 |
| `crop` | 百分比右下锚点裁剪，检查输出 48×48 及四角。覆盖奇数坐标和越界拒绝。 |
| `sharpen`、`denoise`、`dehaze` | 锐化和去雾检查边缘对比度增加，降噪检查噪声区差异减小。 |
| 场景与数据 | 跨午夜、场景增减、遮罩常驻，JSON 阈值 29 → 30 变色，错误对象拒绝，文件、HTTP、MQTT 更新。Modbus TCP、OPC UA 用本地服务完成采集验证。 |
| 模板与图层编辑 | 15 种图层逐项添加，操作排序、启停、复制粘贴、分组、锁定、撤销重做、拖动缩放、吸附、百分比定位、导入导出、保存重载、历史恢复、预览对比。锁定和分组限当前编辑会话。 |
| 实时编码 | 640×360 H.264 输入，组合 17 个常驻层与 1 个场景层，调整缩放、12 fps、码率、GOP、静音和占位，切换 libx264 和 VAAPI QP 23。浏览器解码 512×288，连续观测超过 7,000 帧。移动视口热改中文后超过 3,400 帧。 |
| 拼接 | H.264、H.265 混合输入，自动检查左右布局、时间戳、中断后恢复和连续内容变化。本机浏览器观察 640×240、10 fps、超过 3,000 帧。 |
| 布局 | Chrome 桌面和移动视口共 12 种宽度，320–1,536 px。检查横向溢出、控件、重复 ID 和脚本错误。自动化覆盖 1366×900 和 390×844。实体手机与不同浏览器解码器需单独验收。 |

七个编码器和默认选项均做配置及参数检查。Linux 本机实测软件 libx264 与 VAAPI，包含 H.264 和 HEVC 输入。NVENC、QSV、VideoToolbox、RKMPP、V4L2 M2M 的可用性需按驱动、FFmpeg 构建和设备验证。编码器枚举只说明程序列出的能力。模板启用硬件编码时，解码和图层仍可能占用 CPU。

## 复测命令

在源码根目录准备 Go 1.26 或更新版本、FFmpeg（含 libx264、libx265、drawtext）、Noto CJK 字体以及竞态检测所需的 C 工具链。普通测试可依环境跳过依赖项，CI 单独执行必测视觉组，发现跳过会失败。4K 和实际 VAAPI 分支需显式启用。

```sh
go test -p 1 -count=1 ./...
go test -p 1 -race -count=1 ./...
go vet -p 1 ./...
go test -p 1 -race -tags lite ./...
go test -p 1 -race -tags liteweb ./...
STREAMBRIDGE_TEST_PLAYBACK=1 go test -v -count=2 -run '^TestDecodedPlayback$' ./internal/gb28181
go test -v -count=1 -run '^TestRepeatedPlayback$' ./internal/gb28181 -args -playback-soak 4m
go test -race -count=20 -run 'Test(OutputSessionTCP|RTSPAudioLoss|RTSPVideoLoss|RTSPUDPReorder|VideoSequence|KeyframeRequestAfterOutputCongestion|OnDemandRepeated)' ./internal/gb28181 ./internal/source
go test -run '^$' -bench '^BenchmarkProgramMuxerFanout$' -cpu=1 -benchmem -count=3 ./internal/media
go test -v -count=1 -run '^Test(LayerVisuals|DynamicChinese|PrivacyRecovery|ScenePrivacyPixels|JSONOverlayThresholdColors|StandbyOnPrivacyFailure|DetectionsLivePixels|HEVCFilter|FullFrameVideoSceneExpiresBackToCameraAndRetainsMask|LiveMixedGrid|DecodedPlayback)$' ./internal/filter ./internal/app ./internal/composite ./internal/gb28181
go test -race -count=5 ./internal/source
STREAMBRIDGE_TEST_4K=1 go test -v -count=1 -run '^TestMain10Live$' ./internal/filter
STREAMBRIDGE_TEST_VAAPI=1 go test -v -count=1 -run '^TestVAAPIVisuals$' ./internal/filter
```

`TestRepeatedPlayback` 长测每 200 次输出 Go live heap、runtime sys、RSS、私有页（可用时）、GC、句柄或文件描述符、socket、线程、对象和 goroutine 数，并在 SIP 事务定时器到期后再次采样。Windows 的 RSS 是工作集、PrivateBytes 来自 pagefile usage、句柄是进程句柄数，Linux 的 RSS 是常驻页数、私有页来自 `smaps_rollup`、句柄显示文件描述符数。各项内存数字用途不同，不要相加。

工作台自动测试需要 Node.js、Playwright 和 Chromium。脚本启动独立编辑器，用临时目录中的配置副本验证两种视口，结束时关闭进程。运行时预览、硬件编码和现场点播分别验收。

```sh
go build -o bin/streambridge ./cmd/gateway
npm install --prefix ./bin/ui --no-save --no-audit --no-fund playwright@1.65.2
./bin/ui/node_modules/.bin/playwright install chromium
NODE_PATH=./bin/ui/node_modules node scripts/editor-smoke.cjs ./bin/streambridge
```

现场看到 HTTP 403 时，记录设备、请求时刻和响应状态，在工作台同时查看有无新 INVITE。收到 ACK 后应能看到 TCP 连接、首帧、第二帧和持续增长的写出计数。对同一时段的平台输出还需比较解码顺序、相邻帧内容、播放器丢帧和缓冲。静止场景检测只能提示相似画面，无法单凭相似像素断言停帧。

## 当前本机回归与 Windows 现场状态

2026-12-25，Go 1.27.5 在 Linux amd64 本机对本轮源码完成串行与竞态回归。Standard 串行 776 项、Standard race 776 项、Lite race 546 项、Lite-Web race 548 项通过。`go vet -p 1 ./...`、全部嵌入式 JavaScript 语法检查和 `git diff --check` 通过。历史 ring buffer 的范围/偏移、受控滤镜预览、历史浏览器预览、工作流载荷检查、工作台自动化页面、MJPEG test-source 和 loopback RTSP test-source 加入本轮验证。

TestDirectorBrowserAgainstLiveGateway 在 Chrome、FFmpeg 和 loopback fake H.264 RTSP camera 上连接真实 Go Gateway、Web API、滤镜 RTSP 输出与 MJPEG 预览。race 运行中持续读取 94 个内容不同的 decoded access units，最大观测间隔 804ms。测试覆盖活动播放中的场景图层保存热更新、实际遮罩/场景像素、trigger、renew、cancel、TTL 自动恢复、只产生一个 preview GET、导航后浏览器 request 终止及后端预览处理器归零。非 race 运行读到 130 个不同 access units，最大观测间隔 604ms。该浏览器测试使用合成图像和本机 fake camera。

`director-smoke.cjs` 使用真实嵌入页面、状态化本机 fake API 与变化中的 MJPEG 帧检查运行模式、重试 ID、图层操作、目标分配、日期例外、响应式、向导/专家切换、受控视频 probe/选择/草稿保存和临时预览回收。观察到八个 trigger、五次 cancel、三次 renew、16 种图层入口、三次保存应用、单一 MJPEG preview GET、导航后 reader 归零、390px viewport/doc 宽度一致和零 page errors。编辑过程计数 edit_preview_triggers 为 0。`digital-view-smoke.cjs` 覆盖数字预置、页面内巡航、停止后不再调度、导航复用取消、锁定取消和离页 timer 释放。`editor-smoke.cjs` 用新 Standard 二进制通过桌面/移动流程，含 video layer 配置与说明、保存/导出/重载，扩展视频 PTS、配置历史、变量、品牌及全屏图片图层配置。

`TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask` 使用本机 FFmpeg 生成运动 H.264 MP4，经过安全素材暂存、滤镜编码及输出解码后确认视频替换摄像机画面、时间戳递增、片段结束恢复摄像机帧及后置隐私 mask。`TestVideoSceneGraphMapsMixedMediaInputsInLayerOrder` 核对 image/video/image 三个 FFmpeg 输入索引与参数顺序。该 test 不证明活动 Director 对话中的真实接收端播放或长期子进程资源成本。`go test -race -count=5 ./internal/source` 通过，fake RTSP fixture 覆盖运行中 primary 关闭、backup IDR/Discontinuity 恢复、不同 NAL marker、using_backup、PS/状态 PTS 连续和备用后续预测帧。自动回切策略、异分辨率遮罩坐标与现场设备仍未测试。

本轮 `TestRepeatedPlayback` 30 分钟 fake SIP/GB 点播 soak 通过，工具只保留了通过摘要。另用原测试进行 1 分钟可见采样并等待 SIP 事务 timer settle。起始 live heap 625 KiB、runtime sys 13,334 KiB、RSS 12,320 KiB、handles 10、goroutines 6；1200 次调用、约 60 秒时 live heap 4,913 KiB、runtime sys 28,698 KiB、RSS 23,864 KiB、handles 10、goroutines 6；timer 结束后 live heap 901 KiB、runtime sys 28,698 KiB、RSS 20,932 KiB、handles 9、goroutines 2，文件描述符 10 → 10。高频阶段 heap/对象数和 RSS 增长随 SIP timer settle/GC 回落，runtime sys 保留约 28 MiB。Linux 本次没有 PrivateBytes 采样。它不替代 Windows WorkingSet/PrivateBytes 和现场 30–60 分钟组合操作趋势。

历史缓存专项通过 `TestHistoryRingBoundsAndPayloadOwnership`、`TestHistoryRingDropsOversizedAndAgedEntries` 和 app SourceHistory 测试。缓存复制 NALU/payload 所有权，按年龄/字节/帧数淘汰，并从窗口内下一个视频随机访问单元开始。`/api/source-history` 只返回 codec、PTS/DTS、关键帧、接收时间与字节元数据，不回显视频负载。受控 history 默认关闭，重启清空。

有界 Workflow 核心通过 automation race tests，覆盖节点/载荷/历史容量、事件去重窗口、trailing debounce、cooldown、重试上限、每次 context 超时与并发上限。Standard 工作台的「自动化」页面和 /api/workflow 已接入三个受控动作节点，覆盖同源认证、变量写入、事件录像、场景导演、重复事件和执行历史。它保持同步、无后台 goroutine/timer，尚未接入 YAML 工作流定义、脚本或外部消息 broker。

预览资源专项用真实本地 HTTP handler 和 H.264 PS fanout 进行 128 次连接、读取随机访问帧、取消的循环。每轮结束都检查 handler 与订阅计数归零、队列为空。测试 `go test -race -count=10 -run '^TestRepeatedPreviewCancellationReleasesFanoutResources$' ./internal/editor` 通过，覆盖 1,280 次取消；进程退出后 goroutine 数最多允许与基线相差 3。另有 GB 播放 4,800 次资源回收 soak。真实摄像机/平台和 Windows 现场当前状态不由该本地测试推断。

### 历史 Windows v0.6.0-dev 现场记录

此前部署时，自启动任务 StreamBridge 报 Running 且有 Boot trigger，监听为 0.0.0.0:18080。旧版本观测到输入为 H.264 1280×960 并持续增长帧数。一次采样 RSS 为 20.4 MiB、Go live heap 为 2.06 MiB、runtime sys 为 17.0 MiB、206 handles。该历史单点不能表示当前工作区或当前服务状态，也不是长期资源基线。

本轮 v0.7.0-dev 更新曾在 Windows 的 PowerShell 检查失败，之后保留旧二进制并完成路径核对。本轮 v0.7.3-dev Standard 已通过受控 SSH 上传和 SHA-256 校验后替换到 D:/bird/StreamBridge/streambridge.exe，旧程序保留为 streambridge.before-v073-*.exe 和 streambridge.before-v073-workflow-*.exe。计划任务 StreamBridge 为 Running，程序版本为 v0.7.3-dev，Web 绑定 0.0.0.0:18080，页面返回 200，未认证 /api/status 返回 401，认证 API 返回 200，工作台 workflow.js 与 /api/workflow 返回 200，认证 /api/health 返回 200，未认证 /api/health 返回 401。现场来源 camera-119 为 streaming，帧数持续增加，target-119 为 registered，健康评分为 100。该证据不等同于平台下发 INVITE、播放器连续解码或真实摄像机 PTZ 互操作。

本轮源码已重建 v0.7.4-dev 归档到 `/tmp/streambridge-packages-final3`，包含 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64 各自的 Standard/Lite-Web/Lite 共 18 个无 CGO 包。`sha256sum -c SHA256SUMS`、tar/zip 完整性检查和归档文本凭据扫描全部通过。Windows Standard 包内含安装说明、示例配置、最新场景/日期/数字视角/工作流/验收文档、LICENSE 和第三方通知。现场仍是先前已核验的 v0.7.3-dev，v0.7.4-dev 未部署，因目标主机当前不可达。Lite/Lite-Web 为本机包验证，Actions 本轮尚未在线执行。

工作区源码与文档已提交到本地 `main`。一次 `git push origin main` 超过 15 秒网络等待后超时，本轮不重复重试。远端当前没有收到这些本地提交。

现场 GB target-119 在 v0.7.3-dev 部署后状态为 registered，当前无活动点播会话。尚未向真实平台主动触发播放或将浏览器解码结果归因于网关。Ubuntu 没有部署。
本机 loopback RTSP test-source 使用 FFmpeg TCP reader 运行 2 秒，解码得到 26 帧。该结果只证明合成 fixture、gortsplib RTP 发布和本机 TCP 读取链路，不代表真实摄像机、GB 平台或浏览器互操作。
