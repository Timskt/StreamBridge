# StreamBridge 验收记录与复测

## 主备切换与保护占位

用 `go test -race -count=3 -run '^TestStandbyGenerationReleasesInputButKeepsSlot$' ./internal/filter` 检查订阅和编码名额。在两版 FFmpeg 下分别执行 `GOMAXPROCS=2 go test -p 1 -race -count=3 -v -timeout 5m -run '^TestGBFailbackProtectedResolution$/^H265-Main10-B$' ./internal/app`。12 通正常速度回环和另 6 通延迟生成黑帧回环通过。早期一次正常主路首画超时仍保留在[分辨率切换记录](source-recovery.md#等待保护画面时释放输入队列)。

## 虚拟节目恢复故障

在 Linux amd64 以 FFmpeg 4.4.2 和 8.0.1 分别运行下列命令。三端对话延续和中断位置恢复各 4 轮通过，共解出 408 张画面。首次全量异常与 5.25 秒受控负例见[重试记录](virtual-live.md#恢复过程的编码器重试)。

~~~sh
GOMAXPROCS=3 go test -p 1 -race -count=2 -v -timeout=3m \
  -run '^TestVirtualSourcePublishesRTSPSRTAndWHIP$/^h265$/^g711a$|^TestHEVCRestoreRetriesFromInterruptedPicture$' \
  ./internal/virtualsource ./internal/whipout
~~~

## 工作流右键菜单

2027-01-02，`scripts/workflow-smoke.cjs` 首次全程在桌面节点「单步调试」超时。Chromium 定向跟踪连续两次观察到节点在视口外，浏览器先滚动到目标位置，再派发右键事件。菜单已打开约 13–14 ms，文档才收到同一次滚动的事件，此时节点坐标仍为 (697, 422)。公共菜单之前在收到该事件时关闭。现在按打开时和当前触发控件的位置判断是否发生移动。原页面仍可通过外部点击、Esc 或移动节点收起菜单。

新增断言在旧版复现，更新后的三轮本机 Standard 均可点击「单步调试」。同一轮还核对了滚动 20 px 后菜单关闭以及重新打开。另有一次复测在工作台启动前因 FFmpeg 编码器清单读取超过 5 秒中断，后续使用原预算复测。

## 工作流操作与连接诊断

2027-01-02，Linux amd64，Go 1.27.5。本机三版定向 race 各两轮。`TestWorkflowAudit`、`TestWorkflowConnections` 相关测试检查权限、匿名化字段、时间和数量上限、重复入口、MQTT 断线及回执。编辑员按需读取，认证失败、传输层丢弃及跨进程操作超出本次记录范围。

用当前 Standard 二进制运行 `node scripts/workflow-smoke.cjs <Standard>`，分别设置 `STREAMBRIDGE_TEST_WORKFLOW_METRICS_ONLY=1` 和 `STREAMBRIDGE_TEST_WORKFLOW_CONNECTIONS_ONLY=1`。Chromium 在 1366、390、320 px 均通过。验证了工作流与脚本工作室的筛选和分页、按版本核对受理与执行、Webhook 模拟端 403→503→204、MQTT 退避、适配器状态目录失效与恢复、关闭及离页取消。外部连接面板仅在明确打开或刷新时取样。[采样范围及低配实测](workflows.md#外部连接快照)

## 实体摄像机至公网平台双路点播

本机 SIP 回环用 `TestSignalingCountsOnlyCompletedExchanges`、`TestRegisterSequenceAndGrantedLifetimeOnWire`、`TestLargeSharedCatalogOnWire`、`TestCatalogFailureAfterFirstPage` 和 `TestSignalingMetricsAreScopedToTheirTarget` 等检查注册失败后重试、Digest 和短租约、心跳超时、33 项目录分批确认、第二页拒绝、历史快照和导出指标。`go test -p 1 -race -count=1 ./internal/status ./internal/gb28181 ./tools/fleet` 通过 151 项。Chrome 138 和 Playwright 自带 Chromium 的 `editor-smoke.cjs --loopback-only --monitor-only` 使用合成状态区分未收到邀请、已确认心跳、部分目录失败和 ACK。首次 Chromium 加载页面超时，重跑通过。[字段定义](playback-timeline.md#注册与目录确认)

2027-01-02 18:31 UTC，Linux amd64 的 Standard，基于 `b864779` 加本节信令统计改动。同一条 RTSP/TCP 摄像机输入，H.264 Main、8 位、1920×1080、25 fps、GOP 50。公网平台上两个不同设备身份使用同一 SIP/UDP 服务器。先请求 B 的 HTTPS-FLV，再过 10 秒请求 A，用网关本机受认证原画预览作视频对照。两路均收到 INVITE 和 ACK，网关主动连接平台的 TCP 媒体端。每个身份共收到三次注册确认（含两次续期）和六次心跳确认，退出时两次注销成功。此次未收到目录查询。

| 观测项 | 目标 A | 目标 B |
| --- | ---: | ---: |
| INVITE 至 ACK / TCP 连通 | 9 / 18 ms | 9 / 18 ms |
| INVITE 至网关写完首帧 | 1880 ms | 1905 ms |
| 网关完整写帧 / 最长写出间隔 | 1239 / 58 ms | 988 / 57 ms |
| HTTPS 请求至首批数据 | 2114 ms | 2142 ms |
| FLV 视频 PTS 跨度 / 最大相邻 PTS 差 | 15859 / 40 ms | 15819 / 40 ms |
| 接收端完整视频标签最大到达间隔 | 138 ms | 124 ms |
| 实解帧 / 不同画面 / 与原画匹配 | 398 / 398 / 398 | 397 / 397 / 397 |
| 音频标签 / 视频与最近音频时间差上界 | 400 / 23 ms | 400 / 20 ms |

接收端按 FLV 标签长度与反向长度确定完整边界，截取约 16 秒，仅在内存处理。FFmpeg 单线程解码，两份样本都无解码错误，显示时间戳无回退。对每帧提取 H.264 视频片层，分别从 FLV 的长度前缀和本机预览的 Annex B 起始码还原，按顺序合并后比对摘要。795 帧都能在同时段本机原画中找到，两路交集为 147 帧。音画差只统计音频时间范围内的视频，分别 397 和 396 个点。到达间隔由客户端每次读取最后一段标签字节时的单调时钟计算。平台网页自身的渲染延迟需在该播放器中另测。

双路点播及本机原画对照期间，六次采样的网关 RSS 32.89–33.44 MiB，CPU 为单核 1.4%–3.5%。输入全程无重试或丢包计数，最长输入间隔 59 ms。B 先由媒体对端关闭，A 此后仍从 822 帧增长到 1239 帧。两条点播记录的回收原因均为 `peer_closed`。两条媒体连接和预览均关闭后，文件描述符 13 → 10，协程 24 → 18，与点播前一致。退出码 0，临时登录文件已清理。Windows 现场服务使用不同摄像机和身份，需独立验收。

此前 18:16 UTC 的同时请求中，A 收到邀请并写出 1213 帧，B 的播放地址返回 HTTP 200 和 FLV，解出 39 帧、13 种画面，网关该目标的 INVITE 和写出均为零。无法认定这份视频来自当前输入。首轮 A 在结束截取时直接截断数据，解出 414 张不同画面，解码器有 5 行错误输出。复测按完整标签解码。首轮 B 未收到 INVITE 的原因仍待平台侧对照。

## 变量集合与时间窗口

2027-01-02 UTC，Go 1.27.5、Linux amd64。Standard 变量、工作流、数值与集成授权定向 race 通过 55 项，另开 `STREAMBRIDGE_TEST_COLLECTION_BROWSER=1` 运行 `TestVariablesCollectionBrowser`。Playwright 1.65.2 自带 Chromium 以 1366、390、320 px 验证集合、队列、窗口统计和工作流编辑。Lite 和 Lite-Web 各通过 34 项适用的定向测试。`configs/workflows.example.yaml` 随临时配置通过 Standard 的 `validate`。关键路径包括 32 路对同一修订取队首、100 次并发写入、重复元素保留到期时间、超额写入保留旧值、持久快照失败回滚和重新加载。

`TestVariablesWindowRealDecimalsAtOneHertz` 用注入时钟推进 300 秒。单键 300 项六位小数连同键和修订占 3916 / 4096 字节。`GOMAXPROCS=1 go test -p 1 -count=3 -run '^$' -bench '^BenchmarkVariablesWindow300$' -benchtime=300ms -benchmem ./internal/automation` 在满窗口追加的中位数为 65.370 µs，20641 B、12 次分配。统计中位数 67.323 µs，9040 B、59 次分配。两者均为进程内耗时，HTTP、工作流和持久化需要另计。窗口在读写时淘汰，使用现有变量存储及容量限制。[配置与 API](workflows.md#集合队列和时间窗口)

同一 Standard 程序重跑 `variable-persistence-smoke.cjs`、`script-studio-smoke.cjs` 和 `workflow-smoke.cjs` 均通过。完整工作流首轮在公布启动地址前退出，初始诊断只记录 `startup, 1`。同期宿主机 I/O 压力较高，原错误未分类。保留启动及操作超时，增加固定错误类别和耗时。使用不可列出编码器的测试程序确认夹具可报告 FFmpeg 清单失败，普通环境复测覆盖桌面和手机、重启、定时补偿、图引用、Webhook 及 YAML 热更新。

## GB 点播状态和在播换绑

2027-01-02，`TestGBPlaybackTCPOnWire` 在 Linux 本机以 Standard 工作台、合成 RTSP 相机、SIP 和 TCP 接收端验证了手动 TCP 状态读取。`STREAMBRIDGE_GB_PLAYBACK_BROWSER=1 go test -race -count=1 -run '^TestGBPlayback(TCPOnWire|BrowserAgainstLiveGateway)$' ./internal/editor` 运行两次。Playwright Chromium 与 FFmpeg 8.0.1 逐帧解出 69/69 张，Chrome 138 与 FFmpeg 4.4.2 解出 72/72 张。每轮有 30 种不同画面，相邻均变化，跨帧 RTP 步长 9000，最长接收间隔分别为 103.16 和 102.47 ms。输入为 320×180、10 fps 的无音频 H.264。每轮一次 PLAY，浏览器在桌面编辑和手机只读模式各查询一次，五秒刷新期间读数未重取，帧数继续增长。BYE 后套接字结束、队列回空、原会话查询失效。

另用 `TestGBPlaybackTCPAccess` 覆盖授权、来源检查和参数边界，`TestTCPObservationOnWire` 复现拥塞中应用队列为空而内核尚有未发送字节。两版 Web 的 `editor-smoke.cjs --loopback-only --monitor-only` 使用合成状态覆盖重绘、折叠、取消、过期、零值与缺测，Lite-Web 另加 `--lite-web` 验证原画点播。首次 Chrome 在高磁盘等待时出现一次页面加载超时，临时浏览器配置迁至 tmpfs 后复验。跨平台实际连接仍待验证。[观察成本及边界](playback-timeline.md#按需-tcp-观察)

2027-01-02 UTC，主线组合验证 [GB 点播时间线](playback-timeline.md) 和 RTP 校时。`internal/gb28181`、`internal/status`、`tools/fleet` 的定向 race 在 Standard、Lite、Lite-Web 下各通过 53 个顶层测试。单核 `BenchmarkPlaybackTelemetry` 每次关联 25 张视频和 50 个音频单元，三轮中位数 UDP 5.596 µs、TCP 7.354 µs，均为零分配。该基准只计诊断。

Chrome 138 与 Playwright 自带 Chromium 各用本次 Standard 可执行文件运行 `scripts/editor-smoke.cjs --loopback-only --monitor-only`，在合成 API 下检查同名定位、重排与同秒两通点播。另用本机实际网关和回环相机执行 `TestGBPlaybackBrowserAgainstLiveGateway`、`TestGBTopologyBrowserAgainstLiveGateway` 和 `TestGBAssignmentBrowserAgainstLiveGateway` 的 race。拓扑两端分别接收 48 和 66 帧，38 对相同时间戳的 PS 完全相同，先停一路后另一路继续 28 帧。在播换绑按来源订阅上限 2、3 各一组，接收端分别解码 122 + 114、103 + 98 张，稳定期最长间隔 105.26 ms，换绑最长 898.94 ms。每组一次上游 PLAY、一个共享编码器，遮罩段共 38 对同刻 PS 字节相同，结束后两条会话和队列均释放。

## GB 换绑时的双时钟

2027-01-02 UTC，Linux amd64、Go 1.27.5。`TestRebindAdvancesBothProgramAndRTPClocks` 在一条 TCP 管道上用实际封装器、队列和会话写入器，发送原分支、换绑和切回后的帧。修复前，RTP 前进 11 个刻度时 PES 时间可能重复。旧路从 `2^32 + 90000` 切到零点时，RTP 前进 90，PES 却前进 4294967462 个刻度。另一个相差整整半个 PS 周期的输入，RTP 前进 3600 而 PES 前进 4294970820。仅校正高位仍会把 12 小时的媒体位置切回零点误判为向前跳 406967296 个刻度。回归用合成的时钟起点，实际现场跨圈长播还需单独观测。

修复后七组起点双向换绑，逐包核对序号、Marker、RTP、SCR、PTS、DTS 和 PCMA。另以回设的发送时间核查两秒停顿与时钟相符时保留原步长。`TestProgramDecodeTimeAcrossWraps` 检查 32 与 33 位边界附近 362 个时刻及 SCR 不一致时的回退。三项定向 race 各五轮通过。Standard 相关测试 30 项各三轮，Lite 和 Lite-Web 各一轮。FFmpeg 4.4.2 和 8.0.1 各另跑 11 项三轮 race，含热切、部分 PES 封尾、慢目标与恢复。H.264、H.265 的换绑后 B 帧样本共解出 216 张，逐包核对 432 个 G.711 音频包，按显示顺序每张图对应同刻和 20 ms 后两包音频。下节的双目标微基准复测，16、384、768 KiB 单路校时的三轮中位数各为 1.789、28.905、57.001 µs，零分配。

## GB 多目标时钟平移与慢端回收

2027-01-02 UTC，主线 Linux amd64、Go 1.27.5、FFmpeg 4.4.2 和 8.0.1，分别执行 `STREAMBRIDGE_TEST_PLAYBACK=1 GOMAXPROCS=2 go test -p 1 -race -v -count=1 -timeout=8m ./internal/gb28181`。每版通过 122 个顶层用例，零跳过。H.264 八通随机入会每版解码匹配 480 张，零冻结，ACK 到 IDR 最长 1.882 秒，最长到达间隔 44.27 ms。H.265 四通各版解出 64 张变化帧。热切的两种 B 帧输入各核对 18 张视频和 36 包音频，按显示顺序末点相差 20 ms。Lite 与 Lite-Web 的时钟、分片和恢复定向测试各通过 18 项。

`GOMAXPROCS=1 go test -run '^$' -bench '^BenchmarkSharedTCPFrame$' -benchmem -count=3 -benchtime=250ms ./internal/gb28181`。两条 TCP 路径中一路校时，16、384、768 KiB 三档中位耗时分别为 1.682、28.846、57.034 µs，预热后均为 0 B/op、0 allocs/op。四路同时阻塞在同一张 768 KiB 图时，GC 后堆增量 926,728 字节。独立实测 64 个回环 TCP 连接，文件描述符 7 → 135 → 7，协程 2 → 130 → 2。另测 512 路等待 ACK，64 与 1024 帧队列的预留增量分别为 581,968 和 576,376 字节。[旧版对照与复测命令](performance-soak.md#gb-热切后多目标时钟平移)

## Web 自动端口与启动顺序

2027-01-02 UTC，GitHub Actions `19ec7f7` 的 Standard 遥测回归在读取临时登录文件时收到 `FileNotFoundError`。当次子进程标准错误已丢弃，具体退出原因未知。本地复现两条能产生相同现象的路径，分别是 Web 与 RTSP 指向同一端口、其他监听占用 RTSP 端口。旧版在启动失败前已输出 Web 地址，退出时移除了临时文件。修复后自动选择 Web 端口时避开配置的 RTSP 端口，明确指定冲突端口会报错退出，两个失败样本都没有公布地址或留下登录文件。适配器夹具只输出固定错误类别与退出状态。

`TestAutomaticWebPortAvoidsRTSPListener` 复用真实套接字强制制造同端口，检查原接口、凭据及后续 RTSP 绑定。`TestWebDoesNotAnnounceOnRTSPBindFailure` 用子进程检查被占用的端口。Standard 常规和 race 各三轮、Lite-Web 定向通过。本机 Standard 独立启动 250 次，逐次使用自动分配地址和临时登录文件请求认证状态，250 次成功并在退出后清理。`tools/telemetry` 使用本次二进制和回环服务实跑 42 项，全部通过。合成摄像机的滤镜 JPEG 首次事件 0.92 秒，最长采样间隔 1.00 秒，跟踪预览收到 61 个不同视频单元，最长输入间隔 102.9 ms。

## 授权摄像机和本机双 GB 接收端

2027-01-02 UTC，Linux amd64 上运行含 `19ec7f7` 功能的 Standard，Go 1.27.5、CGO 关闭、`GOMAXPROCS=2`。一台获授权的真实摄像机提供 RTSP/TCP 主码流，H.264 Main、8 位、1920×1080、25 fps、GOP 50，音频为 G.711 A 律 8 kHz。注册服务和两个接收端使用本机回环。此次记录仅覆盖该摄像机至本机接收端的链路，公网平台和 Windows 主机各自验收。

同一按需来源配置两个独立 GB 注册身份，分别 INVITE、ACK，第二路晚约 3.3 秒加入，使用不同 SSRC 和 UDP 接收端口。两路同时在播 32.022 秒。以 `/proc` 统计网关至相机的已建立 TCP 连接，按待机、第一路、双路、仅第二路、待机的顺序为 0、1、1、1、0。输入无重试或丢包记录，采样到的最长输入间隔 55 ms。两端分别重组 RTP 中的 PS，检查视频流类型 0x1b、音频 0x90、时间戳和音频样本数。FFmpeg 4.4.2 单线程连续解码，每张缩至 160×90 灰度后比较帧摘要。

| 接收端指标 | 第一路 | 第二路 |
| --- | ---: | ---: |
| 收到的 RTP 包 / 序号缺口 | 19,897 / 0 | 19,849 / 0 |
| 实解画面 / 不同帧摘要 | 879 / 879 | 872 / 872 |
| G.711 包 / 样本 | 877 / 280,640 | 870 / 278,400 |
| ACK 至首个完整视频帧到达 | 236.77 ms | 927.76 ms |
| 相邻完整视频帧最长到达间隔 | 59.97 ms | 61.85 ms |
| 最大视频 PTS 步长 / 最近音频时间差 | 40 / 20 ms | 40 / 20 ms |

匹配相同 PTS 后，重叠段 779 对视频和 777 对音频 PS 逐字节相同。第一路 BYE 后等待 300 ms，再观察约 3.4 秒，第一路零新增，第二路新增 85 张。第二路 BYE 后 4 秒内回到待机，进程正常退出且两路均注销。双路期间网关平均消耗单核的 2.34%，RSS 采样 30.98–33.11 MiB，Go 堆采样 5.91–10.72 MiB。文件描述符 9 → 12 → 9，协程 13 → 21 → 13。该短窗只统计网关，接收解码器单独运行。

35 分钟的本机轮换端口测试另完成 41,995 通，覆盖 UDP、TCP、BYE 与接收端断开，等待事务到期后服务端事务归零。逐阶段内存和连接计数见[来源端口轮换](sip-port-soak.md#35-分钟来源端口轮换)。

## 配置往返与数字视角库

2027-01-02 UTC，Linux amd64 工作树，Go 1.27.5。三版定向 race 分别通过 Standard 36 项、Lite-Web 31 项、Lite 30 项。两种 Lite 构建跳过仅 Standard 提供的运行场景，Lite 另跳过浏览器。工作台配置专项覆盖 1366、390、320 px。旧客户端只保存日志级别时曾丢失整组 ONVIF、来源录像和通道录像；现有回归逐份比较保存前后的 YAML，再用空对象显式清除。[字段和复测命令](configuration-matrix.md)

Playwright 自带 Chromium、FFmpeg 8.0.1、Standard 实际网关和本机模拟设备，均用 `go test -race -p 1 -count=1 -timeout=3m ./internal/editor` 选择对应测试，环境中提供 Playwright。各用例退出后测得其订阅、会话和处理实例回收。

| 环境开关和测试 | 实测 |
|---|---|
| `STREAMBRIDGE_GB_ASSIGNMENT_BROWSER=1` · `TestGBAssignmentBrowserAgainstLiveGateway` | 每源会话上限 2 与 3，各 1 次拉流、1 个共享编码器、2 个 GB 接收端。遮罩换绑与显式恢复原画，分别解出 199、202 张，保护段 19、20 对同 PTS 字节相同。稳定期最长 107.8 ms，切换最长 1000.1 ms |
| `STREAMBRIDGE_DIGITAL_PREVIEW_BROWSER=1` · `TestDigitalPreviewBrowserAgainstLiveGateway` | 原画、处理分支、虚拟通道与历史共 117 张，稳定期最长 305 ms，转场最长 698 ms |
| 同上 · `TestDigitalPresetBrowserAgainstLiveGateway` | 双窗口分别用 WebCodecs、MJPEG 观看。视角库复制、应用、旧版调用 409、当前版本调用与恢复，处理画布各开一条连接。58、52 张画面，三段内相邻 55、49 对全部变化。最长稳定间隔 107、307 ms，最长转场 777、703 ms。遮罩中心 RGB 峰值 0，边缘通道差至少 243 |

为每个登录窗口区分数字视角活动后，主线重跑 `TestDigitalPresetBrowserAgainstLiveGateway`。两个预览分别采集 56、51 张，分段内 101 对相邻画面全异。稳态最大间隔 109、306 ms，转场最大 779、704 ms。两次旧调用均获 409。另在非媒体回归核对旧窗口取消和新窗口接管。[多窗口及使用方法](digital-view.md#处理版本冲突)

## 数字视角的实时输出与原画历史

2027-01-02 UTC，主线在 Go 1.27.5 下运行 `scripts/digital-view-smoke.cjs` 和 `STREAMBRIDGE_DIGITAL_PREVIEW_BROWSER=1 go test -race -p 1 -count=1 -timeout=2m ./internal/editor -run '^TestDigitalPreviewBrowserAgainstLiveGateway$'`。本机 Standard 网关接回环 H.264、320×180、10 fps、无音轨的模拟摄像机。Chrome 138 配 FFmpeg 4.4.2、Playwright Chromium 配 FFmpeg 8.0.1，分别实解 122 和 128 张，分段内 238 对相邻画面签名全部变化。稳定段最长间隔分别为 398 和 301 ms，切换预置位及恢复时最长为 603 和 702 ms。每轮只拉一次摄像机，遮罩、历史定位与截图裁剪、退出后订阅和处理进程回收均通过。第三方平台接收端、Windows 现场与物理云台单独验证。[复测环境和独立样本](digital-view.md#本机回归)

## MQTT 断线和订阅恢复

2027-01-02 UTC，Linux amd64 的 Standard 独立进程，2 个逻辑处理器，连接回环测试 broker，按需媒体保持空闲。首次端口未监听，5.051 秒后完成订阅及变量回读。其后连续断开八次，重投旧事件和新样本，逐次检查订阅、去重和修订。含认证 HTTP 读取的恢复时间分别为 0.043、1.043、2.044、4.045、8.043、10.043、10.045、10.044 秒。首次就绪、第八次恢复、再空闲八秒的 RSS 为 26.48、27.33、27.34 MiB，均有 22 个协程、10 个文件描述符和 4 个套接字。58.42 秒累计约 60 ms CPU，退出后对端读到 EOF。

另一轮保持 TCP 连接并故意不发首次 SUBACK，旧实现会无限等候，直接关闭本机套接字的试验也未能触发重连。改用读超时后，对端在 10.000 秒收到 EOF。含开机时端口未监听的首次等待，15.054 秒完成重新订阅和变量回读。随后两次断开恢复用时 1.042、2.043 秒，退出时全部回收。常规的迟到确认和明确的拒绝另有独立断言。`TestMQTTVariableBrowser` 与 `TestMQTTWorkflowPublishBrowser` 使用本机 Chromium 和模拟 broker。真实 broker、Windows 和跨平台长测另验。[协议边界与命令](workflows.md#mqtt-恢复的本机验收)

## MQTT 变量输入与去重

主线在 Go 1.27.5 下运行 `go test -race -p 1 -count=1 -run '^Test(MQTT|Workflow|Variable|Integration)' ./internal/{config,automation,editor,mqttclient,app}`，Standard、`-tags=lite`、`-tags=liteweb` 分别通过。Standard 在 Chrome 138 和 Playwright 所带 Chromium 各运行一次 `TestMQTTVariableBrowser` race，桌面和手机均通过。测试用按需空闲来源与回环 broker。第三方 broker、现场断网周期、Windows 常驻开销另验。[消息格式、容量和跨窗口实测](workflows.md#mqtt-变量直写)

## 单端口 SIP 监听与应答

2027-01-02，本机 Linux amd64，Go 1.27.5。`TestSIPListenerRotatingSourcePorts` 修正前仅 16 个 OPTIONS 来源端口加注册应答就留下 18 条地址映射，修正后只有本地套接字。`TestSIPListenerViaReturnPort` 和 `TestSIPListenerViaDialogAndCancel` 复现并修正了异端口回包记录、CANCEL 回包、`received` 和错误 ACK 的处理。注册、对话、设备控制与重复点播相关的 23 项顶层 race 连续五轮通过，Lite 和 Lite-Web 各两轮，三个版本的 GB 包 vet 通过。另用固定及轮换来源端口各跑 1800 通，等待 33 秒后事务数均归零。[复测命令与堆、FD、协程实测](sip-port-soak.md)

~~~sh
STREAMBRIDGE_TEST_PLAYBACK=1 GOMAXPROCS=2 go test -race -p 1 -count=1 -v -timeout=7m ./internal/gb28181
~~~

FFmpeg 4.4.2 和 8.0.1 分别通过 118 项顶层测试。每版 H.264 + PCMA 的 8 通随机入会共实解 480 张匹配帧，ACK 到首个 IDR 最长 1.882 秒，最大帧间隔 44.47 ms。另有 H.265 + PCMU 四次重复点播各版合计 64 张变化画面。本段为模拟平台与独立解码证据。

## SIP 目录分页与对话连续性

2027-01-02，在 Linux amd64 用 Go 1.27.5 对本机回环 SIP 平台连续执行五轮。六项顶层测试共通过 30 次，另有 48 项注册、对话和设备控制相关的 GB 与假 ONVIF 服务定向 race 通过。两个包的 `go vet` 通过。

~~~bash
go test -p 1 -race -count=5 -v -run '^Test(CatalogRename|LargeSharedCatalog|StopDuringCatalog|CancelDistinguishes|RegisterProxy|RegisterDigestLimits)' ./internal/gb28181
~~~

33 项目录在无认证、401、407 下各收齐 11、17、17 页，最大 UDP 报文分别为 1221、1263、1269 字节。分页期间撤掉共享目录仍返回同一份查询快照，关闭可取消未获确认的页面。改名时核对既有会话的四帧 RTP 序号、时戳、SSRC 和变化载荷。另验同 IP 多注册服务下 CANCEL 换端口后的正确事务和重传，以及连续 407、401 和 nonce 过期的 REGISTER。现场平台的目录合并与视频解码待验。[协议细节](protocol-matrix.md#manscdp-与摄像机控制) · [端口轮换与监听池寿命](sip-port-soak.md)

## 双 GB 慢端、4K 突发与长 GOP

2027-01-02 UTC，Linux amd64 上使用本机 RTSP/TCP 摄像机、两个模拟 SIP 平台和两个独立 TCP/RTP/PS 接收端。FFmpeg 4.4.2 与 8.0.1 各跑一遍实速 H.264 + PCMA、H.265 + PCMU 高低负载组合，共 8 组。每组只建立一次 PLAY。快端全程与第二端恢复段共解码并逐帧比对 780 张变化画面，另核对 5400 包 G.711、两路 SSRC 与 RTP 序号、每个 AU 首个 PES 的 PTS/DTS 和重复区间的 PS 字节。

- 3840×2160，25 fps，GOP 25。自然码率最高 72.987 Mbit/s，加入 IDR 填充后的 200 ms 峰值 142.952 Mbit/s。限制第二端 TCP 窗口并暂停读取，单次写入最长 361–373 ms，接收完整画面最大间隔 670.08 ms。慢端发完在途 IDR 后跳过受损预测链，从下一 IDR 实解 25 张。快端每组收齐 50 张、最大间隔 63.98 ms。首个音频包与首张画面的时间戳差值最大 225 个 90 kHz 刻度（2.5 ms）。
- 320×180，5 fps，GOP 40。第二端错过第一张 IDR，等到首张完整画面用时 8.000–8.010 秒。两组 GOP 间插入 8 MiB 加一字节的分片 NALU、同时间戳的 IDR 和后续预测帧。每组只计一次超限，等下一随机访问帧恢复。连续画面最大间隔 207.80 ms。两路 BYE 后核对 EOF、注销和释放，每组测试进程的句柄及协程回到 6 和 2。
- `TestVideoTrackH264ReorderAfterReset` 复现了 H.264 重排学习期的两个问题。5 fps 样本中 B 帧 DTS 晚于 PTS，按原 PTS 截断又可能让 17910、17999 两个解码时刻落在同一毫秒。首次重排参考帧的估算保留一个完整毫秒步长和一毫秒取整余量。用多个初始时钟偏移、提前 1、89、90 个刻度和余量不足的样本验证边界。没有改动显示时间或音频时钟。

~~~sh
STREAMBRIDGE_TEST_PLAYBACK=1 GOMAXPROCS=2 go test -p 1 -count=1 -timeout=3m -v -run '^TestRTSPBurstDualGBPlayback$' ./internal/gb28181 -args -tcp-playback-peers=2
go test -p 1 -race -count=2 -run '^Test(VideoTrack.*|RTSPBurstDualGBPlayback)$' ./internal/source ./internal/gb28181
~~~

Standard 加速模式 race 两轮，Lite、Lite-Web 各一次 race 和两包 vet 通过。以上时间取接收端的完整 RTP 帧到达时刻，FFmpeg 在收包后独立解码。物理链路、真实平台渲染与持续高负载另验。[夹具、资源和独立对照](queue-observability.md#单路-rtsp两个-gb-tcp-接收端与大帧回收)

## RTSP 标记缺失与分片中断

`TestRTSPMissingMarkerAndInterruptedVideoFragment` 经本机 RTSP 连接送入一张缺 Marker 的 IDR 和一张正常 P 帧。两张均在第二个包到达时交给 PS 扇出，分别保留 0 和 3000 的 PTS。随后构造 RTP 序号连续、时间戳不同的两半分片，预测帧被隔离，重获 IDR 后正常出帧。序号丢包统计保持为零。另有同一时间戳重新开始 NAL、提前 Marker、空载荷和起始分片缺失的定向回归。

本机 Standard 上述来源定向 race 三轮共 39 项，GB 含 B 帧的短样本 race 三轮共 12 项，Lite、Lite-Web 各 11 项 race 通过。两版 FFmpeg 复跑实速双接收端八组，共 780 张逐帧匹配、5400 包音频。4K 快慢端最长间隔 78.14 / 659.49 ms，低帧率最长 219.37 ms。每组结束句柄与协程均回到 6 和 2。H.264/H.265 首个大帧前缺标志的独立进程试验见[分片回收记录](queue-observability.md#解包时的超限分片内存和-b-帧时钟)。

## RTSP 交错传输与丢包统计

2027-01-02，Go 1.27.5，Standard、Lite、Lite-Web 各运行 `go test -p 1 -count=4 -race -run '^Test(RTSPTCP(ClockRestartAudio|Audio.*)|TCPAudioProbe|InterleavedLoss.*|RTSPUDP.*Clock.*)$' ./internal/source`，每版 36 次通过。两种回退幅度分别逐包核对 7 个 AU 和 PS，包含 16 位序号回绕。孤立坏时间戳、倒序、重复、静音抑制和视频重同步另有独立覆盖。[测试与开销](rtsp-udp-recovery.md#交错-tcp-的-g711-时钟重启)

2027-01-02，三版各按 `go test -race -count=3 -run '^Test(RTSPUDPSSRC.*|RTSPUDPClockRestartAudio|RTSPUDPReorderedFragmentAndAudioLossAcrossWrap|VideoTrackShortUDPFragmentsReleaseStorage|VideoSequenceHandlesSSRCSwitch|InterleavedLoss.*)$' ./internal/source` 运行 24 次顶层用例。回环检查两个 SSRC 的独立序号起点、真实序号缺口、音视频各自恢复、G.711 归零后下一批 PS 音频及 4096 个小分片的回收。库转交给网关前的重排窗口另列对照。[UDP 回环及保留堆](rtsp-udp-recovery.md)

2027-01-02，Linux amd64 上用 FFmpeg 4.4.2 和 8.0.1 各执行三轮。Standard 的回环测试进程在同一条 RTSP/TCP 流中丢弃一包 PCMA、一包视频，交换同帧内两包，前跳 250 ms、断流 300 ms 并回跳 10 ms。修复前，gortsplib v5.7.1 的原始 TCP 回调将倒序当成 16 位序号的正向大跨度，网关报 65,538。修复后，六轮网关计数均严格为 2。每轮连续实解 18 张变化画面并逐张匹配参考，收到 84 包 PCMA。最长画面间隔 702.15 ms，掉线前后画面间隔 437.3–458.8 ms，最大音频领先 80.38 ms 以内。测试采用 30–60 ms 重连退避。退出后无会话或订阅，命令到期释放两个监听端口。[脚本与边界](test-source.md#standard-回环故障演练)

换 SSRC 同时更改音视频序号起点，单条连接在两次切换后维持零误报，六轮各实解七张恢复画面，最大视频 PTS 步进 64.4 ms，最大音画差 33.8 ms。另验 UDP 重排、重复包、自动切换传输、回绕后丢包、位图边界、无 Marker、缺口结算与音频丢包。Lite、Lite-Web 定向 race 和两包 vet 均通过。

~~~bash
go test -race -count=3 -v -run '^TestRTSPFault' ./cmd/gateway
go test -p 1 -count=3 -race -v -run '^Test(InterleavedLoss|RTSP(AutoTransport|AudioLoss|VideoLoss|UDPReorder|SwitchVideoSSRC|G711PayloadLifetime)|VideoSequence|KeyframeFeedback)' ./internal/source
~~~

## PS 扇出与音频队列

2027-01-02，Linux amd64 主工作区使用 FFmpeg 4.4.2 与 8.0.1，按下列命令各跑三轮。覆盖 RTSP/TCP 和 UDP 接收缓冲生命周期、G.711 单包超限和 PS 池上限。H.264 配 PCMA、H.265 配 PCMU 每轮快端 32 张与慢端恢复的 16 张均由 FFmpeg 实解并与参考画面逐张一致。慢端还收到在途首张画面。快慢端最大写出间隔 40/320 ms 使用 Go 虚拟时钟，音画末包时间戳差 20 ms。退出后队列和订阅清零。[资源基准及条件](performance-soak.md#ps-批量读取音频与慢端恢复)

~~~bash
GOMAXPROCS=2 go test -p 1 -race -count=3 -run '^Test(OverBudgetG711PreservesQueuedPictures|PSBuffer.*|RTSPG711PayloadLifetime|PooledPSBlockedPeerDecodedRecovery)$' ./internal/media ./internal/source ./internal/gb28181
~~~

## 主备回切时的整毫秒边界

`9b64cb1` 的 [GitHub Actions](https://github.com/Timskt/StreamBridge/actions/runs/53334163355) 在 Standard race 的 `TestGBFailbackProtectedResolution/H265/mask-at-224` 报告第 26 帧 RTP 611921、PES PTS 与 DTS 均为 615510。该次日志未输出上一帧 DTS。本机 `TestStandbyRecoveryAdvancesProgramClock` 固定最后一张占位图 RTP 为 611910，首张恢复图为 611921，修复前两次封装均读到 DTS 615510。两个 RTP 时间戳相差 11 个 90 kHz 时钟刻度，投影到 PS 毫秒时钟落在同一格。修正后同时验证同一毫秒、刚好跨毫秒和时钟归零，逐包检查恢复后一张预测帧、PCMA 对齐和 PS/RTP 时间前进。

Linux amd64、Go 1.27.5，FFmpeg 4.4.2 与 8.0.1 各跑 `go test -race -count=3 -run '^TestStandby' ./internal/filter` 及 `go test -race -count=1 -run '^TestGBFailbackProtectedResolution$' ./internal/app`，8.0.1 另对上述出错子项连跑五轮。合计 17 个回环对话实解 1405 张，检查 3455 包 PCMA。全程最长视频间隔 1.115 秒，含 1 秒断流判断。越界占位共 66 帧，备用音频 0 包，最长静音 5.152 秒含 5 秒主路探测。有效画面与同源最近音频的最大时间差为 19.88 ms。每通核验 BYE、队列、编码器和模拟相机连接回收。

## RTSP 等待首画与故障转移

主工作区以 FFmpeg 4.4.2、8.0.1 各跑一轮 `go test -race -p 1 -count=1 -run '^TestGBFailbackProtectedResolution$/^H265-Main10-B$' ./internal/app`。模拟主备 HEVC Main10 每组 10 张含 6 张 B 帧，逐帧核对 H.264 接收端显示顺序、像素和遮罩。四通共实解 392 张，收到 941 包 PCMA。遮罩有效的两通各 18 张主路、124 张备用、15 张恢复。越界两通各 6 张全黑占位且备用音频 0 包。全程最长视频到达间隔 1.118 秒（含断流判断），越界期间最长静音 5.125 秒（含等待 5 秒主路探测），有效画面最近同源音频时间差小于 19.76 ms。核对同一会话、BYE 记录和资源归零。[单核对照与像素检查](source-recovery.md#hevc-main10-与-b-帧的主备切换)

扩展 `TestGBFailbackProtectedResolution` 后，主工作区以 FFmpeg 4.4.2、8.0.1 各复跑一轮 race。H.264 和 H.265 Main 8 位输入各四个 GB 对话，合计实解 808 张 H.264 画面。H.265 组收到 964 包 PCMA，备用画幅不足以容纳遮罩的两轮各解出 6 张黑帧、备用音频 0 包。主路 PLAY 至恢复受保护画面 53.57–79.32 ms，连续画面段内最长间隔 45.38 ms，含断流判定的最长间隔 1.095 秒。另一次普通构建首轮有 468.37、494.45 ms 两个回切样本，其原因待核。以上是回环模拟相机与平台的接收端结果。[分版数据、CPU 与 RSS](source-recovery.md#h265-主备输入与-h264-受保护输出)

`TestRTSPPacketTimeoutDoesNotRoundActivityToSeconds` 让 50 fps 回环相机跨过传输层的整秒检查。`TestGBFailbackProtectedResolution` 在原 GB 对话里切换不同分辨率输入。主线用 FFmpeg 4.4.2 和 8.0.1 各跑一轮 race，合法遮罩两轮各实解主路 20 张、备路 126 张、恢复主路 15 张。包含 1 秒断流判定的最长视频间隔为 1086.2 ms，最大相邻音画偏差 19.88 ms。遮罩越界两轮分别实解 9、8 张全黑占位图，未收到备用源音频。初版退避引起的静音间隔为 8.314、7.902 秒。[命令及边界](source-recovery.md#2027-01-02-主备变更分辨率时的-gb-遮罩和恢复)

合入换路提前复检后，主线按上述 FFmpeg 版本各复跑一轮 `TestGBFailbackProtectedResolution` race。合法遮罩两组各 161 张，越界两组各 20 张主画面、6 张黑帧、15 张恢复画面，备用音频均为零。越界后主路 PLAY 至第一张受保护画面为 80.75/53.47 ms，最长静音 5.130/5.098 秒，含 5 秒主路探测等待。同源画面最近音频偏差最大 19.88 ms。另跑 `TestInputPathRetry*`、`TestProcessingFirstPictureSupersedesLateStandby` 各 20 轮 race，覆盖退避、编码名额、公平排队、资源释放和自动化状态可见性。[跨版本样本和命令](source-recovery.md#切换期间的滤镜恢复)

输出端由 `TestDescribeOnlyReleasesDemandAndAllowsDelayedSetup` 和 `TestDescribeOnlyReleasesRetiredRoute` 检查空闲回收。认证查询后持续发 OPTIONS 保活，路径释放唯一的源订阅，原连接仍能重新 SETUP 并通过 PLAY 接收连续的 H.264 和 PCMA。另验更换凭据后旧客户端无法订阅新输入。[空闲周期和复测命令](rtsp-idle-lifetimes.md)

2027-01-02，主工作区执行以下定向 race 两轮。回环相机先送 24 帧后断开，备路持续发送预测帧与音频，恢复主路后收到 12 帧。两个订阅共用 PS，同一个 FFmpeg 解码器连续解出 36 张变化画面。测试读取超时为 120 ms，最长输入间隔分别为 640 和 635 ms，两处 G.711 采样的最大音画时差均低于 3.1 ms。另有单路长 GOP、冷启动、纯音频和备用源首帧前的探测时序检查。[实际秒数和两版 FFmpeg 数据](source-recovery.md#2027-01-02-主备首画期限与连续解码)

~~~bash
go test -p 1 -race -count=2 -v -run '^TestRTSP(StartupWithUnusablePrimary|LongGOPBeforeFirstFrameDeadline|BackupMustPublishBeforeProbingPrimary|ReconnectAfterPredictiveOnlyBackupDecodesSharedPS)$' ./internal/source
~~~

## GB 热更新与订阅名额

`TestGBAssignmentBrowserAgainstLiveGateway` 在回环 RTSP、SIP 和两个 UDP 接收端上，分别以 `max_sessions=2` 与 `3` 验证原画、单路遮罩、两路共用遮罩、逐路明确切回原画。两个版本 FFmpeg 四组 race 的稳定段最长间隔 103.722 ms，切换最长间隔 1046.937 ms。每组校验原对话双方 tag、连续时间戳、随机访问帧、编码及摄像机回收。该样本无音轨。另跑 `TestResumeDirectPS*` 和已存在的阻塞 TCP、待 ACK 预留、目标分支确实已满等定向测试，Standard race 各 10 轮和两种 Lite 标签各 1 轮通过。[复现、逐组样本和命令](scene-director.md#同一摄像机两路-gb-在播换绑)

## 签名通知的 AMQP 有效期

[Actions 53321438975](https://github.com/Timskt/StreamBridge/actions/runs/53321438975) 在 `7b40ed3` 的通知桥回归中读到 300041 ms，超过 300000 ms 限额。测试使用固定的两位小数 `.12Z`，同一秒的前 120 ms 内可能生成略超前的时间。旧实现直接把可接受的时钟差加进剩余有效期。固定时钟在本机重现了超前 41 ms 和 5000 ms 两个边界，独立 Python 进程和回环 AMQP 端另收到了 300184 ms。

`test_notification_clock_skew_never_extends_ttl` 覆盖前后偏差、5 秒边界和过期时刻。`test_notification_clock_step_during_amqp_connection` 在消息发送前模拟校时，验证 2 秒上限、剩余 97 ms 和到期拒发。`test_notification_bridge_auth_confirm_and_recovery` 保留原始 300000 ms 上限，固定用稍快的发送端检查确认、退信和重试。三项回归均在 Linux 回环通过，外部 RabbitMQ 另验。

## 实时预览与工作流热点

2027-01-02，[Actions 53317255987](https://github.com/Timskt/StreamBridge/actions/runs/53317255987) 在 `5e03c6e` 通过遥测子进程联调，随后 Standard 桌面和手机工作流测试等待热点可见超时。旧夹具送完单张 JPEG 就结束 HTTP 响应，工作台随预览结束收起正式操作入口。本地同样复现。

`scripts/workflow-smoke.cjs` 现在启动同版回环 RTSP 源，网关按需拉流、滤镜处理并持续提供 MJPEG。Linux 上用 Playwright 1.65.2 自带 Chromium、FFmpeg 8.0.1 和 Standard 网关跑完整脚本，1366×900 和 390×844 均已通过。画布降采样至 32×18，取得至少四种像素后实际点击热点。工作流写入值与预期一致，场景切换请求成功，预览请求始终只有一条，停止预览后按钮隐藏。此项只验证本机交互和网关联动。场景实际输出画面按独立的媒体解码测试验收。

## 画质增强框选与触屏定位

2027-01-02，GitHub Actions [53246379583](https://github.com/Timskt/StreamBridge/actions/runs/53246379583) 在 Standard 手机画质增强用例的 X 坐标断言失败。Linux 上用同一提交 `41ad5f5` 和 Playwright 1.65.2 自带 Chromium 重现。新增选区时聚焦下方的数字框让页面滚动了 541 CSS px。测试把网格滚到视口顶端后，落点 y=75.97 px 被底边在 127.14 px 的吸顶工具栏接收，X 仍为初值 25%。

新增、切换、移除区域时，页面保持焦点在区域选择器或添加按钮，并根据当前工具栏高度和可见空间调整滚动。回归从页面停留位置直接操作，用 `elementFromPoint` 检查两个落点。手机发送触摸取消后先检查选框恢复，再重新拖动提交。四个百分比的误差均须小于 1 个百分点。另用键盘把 X 改到 16.1%，再从磁盘回读四个字段。

| 本机 Chromium | 工具栏底边 / 网格上下界（CSS px） | 起点 → 终点（CSS px） | X、Y、宽、高 | 连续播放 |
|---|---|---|---|---|
| 1366×900 鼠标 | 60 / 537.25–718.72 | (1020.53, 618.91) → (1165.72, 700.57) | 15%、45%、45%、45% | WebCodecs 66 张变化画面，同编码器最长间隔 108 ms，处理图重建 804 ms |
| 390×844 触屏 | 127.14 / 188.03–356.78 | (90, 263.97) → (225, 339.91) | 15%、45%、45%、45% | MJPEG 30 张变化画面，同编码器最长间隔 312 ms，处理图重建 404 ms |

手机独立连续三轮及两端整组通过。桌面 32 个预设逐一应用，224 张变化画面，最长间隔 1150 ms，编码进程 RSS 采样峰值 51.3 MiB。每端使用本机 Standard 和合成 RTSP，只有一次 PLAY，关闭后摄像机会话、编码进程和测光状态均释放。

GitHub Actions 在 `bad09a8` 上复跑通过了画质增强桌面与手机用例，耗时 129.65 s。两个落点均命中网格，坐标和工具栏位置与上表一致。桌面 32 个预设共采集 224 张变化画面，最长间隔 1038 ms，编码进程 RSS 采样峰值 59.8 MiB。该轮 Standard 随后在手机数据组件过期检查失败，其他 22 个作业成功。[Standard 日志](https://github.com/Timskt/StreamBridge/actions/runs/53273238918/job/164978586172)

同轮复测发现，原画和效果在 300 ms 刷新间隔内相继解码时，首对 PTS 可能仍显示等待。现以两路首次同时就绪为显示起点，后续继续限频。浏览器在首对画面绘制完成后立即检查读数。WebCodecs 原画与草稿分别绘制 70 和 52 帧，连续播放段最长间隔 103 和 102 ms。手机 MJPEG 分别绘制 64 和 48 帧，最长均为 203 ms，按格式提示缺少 PTS。两组关闭后预览读者与解码器均为零。

### 编辑时的草稿替换和静态参考

2027-01-02，`8e96301` 的 Actions 运行 53352768905 在 `editor-smoke.cjs` 局域网 HTTP 对照的「恢复原画」失败。原夹具一次发送有限帧并结束连接。固定原画时浏览器只读不解码，迅速读完后按正常断流逻辑退出对照。本机可复现两侧画布均被撤下。改用回环 HTTP 每 100 ms 发送一张合成 JPEG，直到浏览器取消。断言左侧固定期间右侧仍在变化，恢复后左侧继续变化，关闭后 3 秒内两条连接都结束。Chrome 和 Playwright Chromium 定向通过。完整 `node scripts/editor-smoke.cjs <Standard>` 启用本机私网 HTTP，Chromium 1366、390 px 及只读账号通过。首次全程在手机素材上传等待超过 8 秒，临时目录迁至 tmpfs 后全程通过，原等待上限保留。

主线另用 FFmpeg 8.0.1 和 Playwright 自带 Chromium 做回环 race。WebCodecs 下原画与草稿 70、53 张，稳定期最长间隔 104、108 ms。MJPEG 下分别 64、50 张和 206、204 ms。两次正式 RTSP 各只有一个上游，最大间隔 435、1057 ms。FFmpeg 分别解出应用前后 137 / 30 张和 161 / 39 张，色块只在应用后切换。草稿重建最长 1692 ms。

本机浏览器在 1366×768、390×844 和 320×640 使用真实工作台、模拟 API 和连续合成 MJPEG。早期 320 px 的一次失败缺少分项记录。现在 `STREAMBRIDGE_PREVIEW_CONTROLS_ONLY=1` 对每段取八次像素变化，仍在五秒内要求至少四种颜色、最长相邻间隔小于两秒，排除清屏像素。失败时记录样本及末尾停帧时长。静止、反复清屏、只在三色间循环和 2.3 秒停顿四个负例都被拒绝。

主线 Chromium 在定向和全程 `node scripts/director-smoke.cjs` 中各采 12 组、48 条连接，每组均满足八次变化、四种颜色，最长间隔 104 ms。各视口离页后读者均为零。完整 `node scripts/editor-smoke.cjs <Standard>` 通过实际保存及回读。图层位置测试含 1366、390、320 px 触摸、键盘、定位和冲突取消。[多选定位与对齐](scene-director.md#多选定位与对齐)

- 模拟浏览器拒绝解码后，350 ms 兼容切换和 550 ms 编辑防抖共用一个待执行请求。受保护草稿的宽度从 320 经输入中的 4 变为 480，仅提交 480 的兼容请求。再改成 384 时沿用兼容模式。每个请求都带遮罩。停止预览和离页都取消待执行请求。
- 滑动分界在 60% 时让草稿返回校验错误，分别在 55% 和 65% 处检查浏览器命中区域。原画仅出现在左侧，修改宽度恢复右侧出帧，原画连接始终只有一条。原画流结束会取消另一侧，撤下停帧和固定操作，留下停止原因。
- 单独使用浏览器合成 `VideoFrame` 与模拟解码回调，在 90 kHz 计数跨过 32 位回绕时送入同刻帧。原先两次回调先后更新会误报 100 ms，固定原画后又误报 700 ms。现在首对即时显示，后续以最多一个待执行的浏览器绘制回调合并同次刷新，实时同刻样本偏差为 0。固定时显示实际参考帧 PTS，恢复后用两侧新帧重新计算。两侧各自解码，异步到达的画面仍可能有时间差。MJPEG 只显示静态或实时状态和格式限制。
- `internal/editor` 定向 race 覆盖身份、同源、负载上限、双路名额、随机访问、H.264/H.265 分帧和取消。Standard 通过 10 项，Lite、Lite-Web 各通过 8 项并跳过 2 项 Standard 草稿接口测试。各执行 128 轮取消，订阅与排队帧均归零。

本次另用 `TestFilterPreviewCompareAgainstLiveGateway` 启动 Standard、320×180 10 fps 合成 H.264 RTSP 源、Chrome 与一条始终订阅正式输出的 RTSP 连接。各模式单次运行，以下成对数字按原画和草稿排列。连续段排除主动固定和草稿重建，切换列单列改色、换模板、切回模板三次操作至画面出现目标色的时间。

| 浏览器预览 | 绘制帧 | 首帧 ms | 连续段最长间隔 ms | 三次切换 ms | 正式 RTSP 不同负载 / 监测 AU | 正式 RTSP 最长间隔 ms |
|---|---|---|---|---|---|---|
| 1366×900 WebCodecs | 70 / 52 | 208 / 277 | 103 / 104 | 1219 / 1533 / 1570 | 143 / 154 | 576 |
| 390×844 MJPEG | 64 / 48 | 274 / 275 | 207 / 208 | 1792 / 1294 / 1290 | 176 / 188 | 133 |

每组只有一次上游 PLAY。正式输出经 FFmpeg 解码先为原配置绿色，应用后才变成红色。固定原画期间新增原画绘制为零，效果持续变化。模拟一次 429 后草稿恢复，加入隐私层后关闭原画，受保护像素保持黑色。两组网关 RSS / Go 存活堆单次采样分别为 30.59 / 2.73 和 33.18 / 3.93 MiB。MJPEG 的两个预览解码子进程另占 93.94 MiB RSS。关闭后两组的预览请求和预览解码器均归零，正式 RTSP 接收端退出后约 11 秒释放上游。此处为本机视频回环，音频、外部 GB 播放器和现场持续占用待验证。

场景编排联调期间，RTSP 接收端收到 1076 个可解码访问单元，最长间隔 761 ms。主、次输出分别采集 98 和 188 帧进行遮罩及插播检查，遮罩区域暴露帧数均为零。触摸模拟另验了 1920×1080 画布上 160×96 小遮罩的中心拖动、角点缩放、第二触点抬起、取消和撤销历史。数字云台的双指中心、触控期间动态像素和退出回收见[实时控制台](live-console.md#浏览器内数字视角)。

~~~bash
STREAMBRIDGE_ENHANCEMENT_BROWSER=1 go test -v -count=3 -timeout=6m ./internal/editor -run '^TestEnhancementBrowserAgainstLiveGateway$/^phone$'
STREAMBRIDGE_ENHANCEMENT_BROWSER=1 go test -v -count=1 -timeout=5m ./internal/editor -run '^TestEnhancementBrowserAgainstLiveGateway$'
STREAMBRIDGE_TOUCH_POSITIONING_ONLY=1 node scripts/director-smoke.cjs
STREAMBRIDGE_PREVIEW_CONTROLS_ONLY=1 node scripts/director-smoke.cjs
STREAMBRIDGE_PREVIEW_COMPARE_BROWSER=1 go test -v -count=1 -timeout=3m ./internal/editor -run '^TestFilterPreviewCompareAgainstLiveGateway$'
STREAMBRIDGE_DIRECTOR_BROWSER=1 go test -v -count=1 -timeout=3m ./internal/editor -run '^TestDirectorBrowserAgainstLiveGateway$'
~~~

## 滤镜帧率与组件过期

2027-01-02，GitHub Actions 的 `363e1ae` 已通过桌面与手机画质增强、五类数据组件和二维码检查，三组分别用时 120.17、13.36 和 13.33 秒。长 GOP 插播组通过后，资源脚本在导入 Pillow 时失败。CI 已加入系统包和同解释器导入检查。随后本机发现的接收端退出阻塞及两版 FFmpeg 复测另记。[Standard 日志](https://github.com/Timskt/StreamBridge/actions/runs/53289460957/job/165030353330) · [双版本回收短测](performance-soak.md#双版本回收短测)

2027-01-02，使用 320×180、10 fps 的本机合成 H.264 和 FFmpeg 8.0.1，手机组件过期检查连续四轮复现失败。3 秒 TTL 到期后，在写入后 3484–3491 ms 首次看到空值，第四张空值画面在 4983–4992 ms 出现，超过 4900 ms。输出 SPS 标记为 20 fps，紧凑预览读裸码流时推算的帧间隔为 50 ms，抽帧后实际约每 500 ms 收到一张画面。

H.264 输入经 libx264 处理、未主动降帧且输入帧率有效时，输出 SPS 的 tick rate 取标称帧率的两倍。保留数据包原有 PTS/DTS。两版 FFmpeg 的 `TestFilterPreservesNominalFrameRate` 均逐一检查 H.264 的 10 fps、30000/1001 fps 和 HEVC 的 10 fps 各 16 张输出，核对每个随机访问点的 SPS，以及每张图的时间戳误差小于 1 ms。手机同一用例在 FFmpeg 8 下连续四轮通过，首个空值在 3349–3383 ms，第四个在 4049–4085 ms。进度条要求首空值早于 4500 ms 且确认早于 4900 ms，连续四帧至少三种动态像素。两版浏览器 race 样本见[数据组件验收](canvas-widgets.md#本机验收)。

~~~bash
go test -count=1 -run '^Test(FilterPreservesNominalFrameRate|HEVCFilter|EncoderArguments)$' ./internal/filter
STREAMBRIDGE_WIDGET_BROWSER=1 go test -v -count=1 -race -timeout=3m ./internal/editor -run '^TestCanvasWidget(QR)?BrowserAgainstLiveGateway$'
~~~

## 虚拟频道试播与重启续播

- `TestVirtualDraftPreviewKeepsFormalClockIdle` 在本机分别解码 6 张草稿和正式画面，核对连续变化与遮罩，最长帧间隔约 101 ms。配对、名额不足时正式节目抢占和保护绑定变化撤销由 `TestProgramTrial*` 覆盖。
- `TestVirtualSourceBrowserAgainstLiveGateway/trial_clock` 用 Chromium 1366、390 px 实测同一网关内的原画和效果对照、打开留存开关、保存、应用和状态读回。每侧 9 张不同画面，最长间隔 201/206 ms，两侧保留节目输入遮罩。试播期间正式分支启动次数为零。随后的正式预览关闭约 507 ms 观测到回收。
- `TestVirtualProgramProgressAcrossGatewayProcesses` 在 Linux 启动实际 Standard 进程，从回环 HTTP 预览读取 H.264 并用 FFmpeg 实解。FFmpeg 4.4.2 两轮及 8.0.1 一轮 race 均通过。每轮 `resume` 均从 600 ms 恢复，`advance` 首帧移至第 32–33 帧，`wall` 在重启前后首帧分别位于第 43–44 帧和第 76–77 帧。最长相邻帧间隔 100.85 ms。核对首访问帧、PTS、视频亮度、恢复状态、私有文件与工作进程退出，第三次启动关闭持久化并确认记录清理。
- `TestVirtualProgramPersistenceTogglesDuringPlayback` 验证留存开→关→开时同一编码 PID 和启动次数、90 kHz 时间戳持续，记录同步写入和删除。`TestProgramCheckpoint*` 覆盖出现规则与节目文件独立损坏、共享锁、文件权限、路径别名、时间边界、遗留临时文件和素材目录隔离。运行中校时、异常退出后的续播精度、Windows 文件系统与现场播放另行验收。

~~~bash
go test -race -p 1 -count=1 ./internal/config ./internal/virtualsource ./internal/app -run 'TestVirtualSourceProgressConfig|TestProgramTrial|TestVirtualDraftPreviewKeepsFormalClockIdle|TestVirtualProgramPersistenceTogglesDuringPlayback|TestProgramCheckpoint'
go test -race -p 1 -count=2 ./cmd/gateway -run '^TestVirtualProgramProgressAcrossGatewayProcesses$' -v
STREAMBRIDGE_VIRTUAL_SOURCE_BROWSER=1 NODE_PATH=<Playwright依赖目录> go test -race -p 1 -count=1 ./internal/editor -run '^TestVirtualSourceBrowserAgainstLiveGateway$/^trial_clock$' -v
~~~

## 有效直播时长与自动插播

- `TestAppearanceLiveDurationOneHourAcrossOutputs` 用虚拟时钟逐帧跨越 3599、3600 秒。两路错峰交接的重叠时段只计一次。纯预览运行一小时不计时。断流续计、连续计时、下一次跳过、配置热更和状态文件异常由 `TestAppearanceLiveDuration*`、`TestAppearanceCheckpoint*` 覆盖。
- `TestLiveDurationAcrossGatewayProcesses` 在 Linux 启动实际 Standard 网关进程、回环 RTSP 相机和 FFmpeg 接收端。先正式输出四秒，正常停机，经过停机间隔和超过五秒的独立 MJPEG 预览仍只读到四秒。恢复正式 RTSP 后触发一次插播。连续三轮 race 各解出 42 张摄像机、12 张插播、8 张恢复图，逐帧核对遮罩。正式首帧至插播首帧 5.001–5.022 秒，最长帧间隔 0.992–1.022 秒。第三进程读回次数上限，关闭后摄像机会话清零。
- `TestGBLiveAppearanceSequence` 经本机合成 RTSP 摄像机和同一 GB TCP 点播解出 190 帧，依次为基线 4、欢迎 26、预告 27、插播 40、片尾 41、恢复 52。逐帧对比画面和遮罩，使用一次相机 PLAY、同一 SSRC 与连续序号。最大墙钟帧间隔 1.066 秒，视频与音频最大相邻 PTS 差均为 1 秒，最大邻近音画 PTS 差为 0。收到 372 个 G.711 包。切换期间累计八次启动编码器，末段采样 RSS 50.07 MiB，零队列溢出、过期与丢帧。全部规则结束后定时器、观察者和计时状态释放，BYE 后连接与媒体回收。
- `TestDirectorBrowserAgainstLiveGateway` 的本轮 Chromium race 通过。浏览器预览及 RTSP SETUP 均不推进正式计时，实际 RTSP 播放触发并解码插播、EOF 恢复和逐帧遮罩。整套场景操作期间收到 1109 个可解码访问单元、706 个不同载荷，最长收帧间隔 838 ms，页面无异常。

```bash
go test -race -p 1 ./internal/app -run 'TestAppearance(LiveDuration|Checkpoint)|^TestGBLiveAppearanceSequence$' -count=1
go test -race -p 1 ./cmd/gateway -run '^TestLiveDurationAcrossGatewayProcesses$' -count=3
STREAMBRIDGE_DIRECTOR_BROWSER=1 NODE_PATH=<Playwright依赖目录> go test -race ./internal/editor -run '^TestDirectorBrowserAgainstLiveGateway$' -count=1 -timeout=3m
```

### 直播切换与首包音频

2027-01-02，GitHub Actions 在 `5139c29` 的 `TestGBLiveAppearanceSequence` 中记录到 1.98 秒音频 PTS 间隔，最大邻近音画差 979.88 毫秒。本机用临时 Go overlay 将回环相机第一包 PCMA 延后 2 毫秒。第 3 秒和第 6 秒各有一张单独的摄像机关键帧触发下一场景。先前的音频队列只放行时间戳小于等于首帧的包，稍晚到达的同一时段声音随旧编码器退出而丢失。一次失败的音频间隔达到 2 秒，最大邻近音画差 997.63 毫秒。

修正后，`TestSceneCameraAudioStartsWithFirstPicture` 在虚拟时钟上分别让 PCMA 提前入队、PCMU 在首帧后到达，验证首个 20 毫秒窗口、精确时间戳、音频内容与后续包的等待。与混音边界合跑 10 轮 race，通过。FFmpeg 4.4.2、8.0.1 各四轮带 2 毫秒扰动的完整 GB TCP race 均通过。每轮解出 188–191 张画面，367–370 个相机音频包，最长视频到达间隔 1.075 秒，视频和音频最大 PTS 间隔均为 1 秒，最大邻近音画差 17.64 毫秒以内。上游只拉一次，每张画面校验遮罩。另在原始节拍复测两轮，静音、素材音轨、混音、循环与退出回收专项通过。生产路径沿用原有队列，网关按包转发，声音随有效首帧放行。

~~~bash
go test -p 1 -race -count=10 -run '^TestScene(CameraAudioStartsWithFirstPicture|MixWaitsForCameraSamples)$' ./internal/filter
go test -p 1 -race -count=2 -run '^TestGBLiveAppearanceSequence$' ./internal/app
~~~

### 一小时实速 GB TCP 回环

`TestGBLiveAppearanceHour` 在 Linux amd64 用 320×180、25 fps 的合成 RTSP 输入运行 3621.8 秒。开启一次摄像机 PLAY，保持一个 GB TCP 点播对话、同一 SSRC 与连续 RTP 序号，经同一个 FFmpeg 接收器解码 90,376 张。表中时间相对于第一张正式写出的视频，主要阶段均检查颜色、像素内容、遮罩和恢复。

| 阶段 | 首张时间 | 解码张数 |
| --- | --- | ---: |
| 欢迎图 | 1.052 秒 | 226 |
| 59:50 预告 | 59 分 51.043 秒 | 226 |
| 满一小时插播 | 1 小时 2.082 秒 | 40 |
| 自然结束后的片尾图 | 1 小时 4.042 秒 | 366 |
| 恢复摄像机 | 1 小时 19.004 秒 | 38 |

从第一张片尾图到第一张恢复画面为 14.961 秒。全程收到 180,745 个 G.711 A 律包，最长视频到达间隔 1.080 秒，最长视频与音频 PTS 间隔均为 1 秒，最大邻近音画 PTS 差为 0。伪 registrar 授予 60 秒有效期，90 次提前续期和 724 次 Keepalive 应答通过。结束检查显式注销、媒体订阅和编码器退出。

第 26 分钟至第 59 分钟采样中，同一编码 PID 的 RSS 为 50.20 MiB，测试进程 RSS 约 27 MiB，保持 21 个 FD、8 个 socket、34 个协程。累计八次启动编码，90,377 帧进入、90,376 帧输出，峰值队列 5 帧、947 字节，零丢弃、溢出、过期。BYE 后回到 10 个 FD、5 个 socket、12 个协程，活堆 1.33 MiB，编码 PID 为 0。测试进程数据包含同进程的本机模拟端。

~~~bash
STREAMBRIDGE_TEST_LIVE_HOUR=1 go test -count=1 -timeout=70m -v -run '^TestGBLiveAppearanceHour$' ./internal/app
~~~

以上为 Linux 本机回环和 Chromium 证据。现场一小时播放、第三方平台解码和 Windows 原生状态文件单独验收。[规则配置与恢复边界](scene-director.md#按有效直播时长触发)

### 计时输出编辑与分支提示

`STREAMBRIDGE_LIVE_OUTPUT_ONLY=1 NODE_PATH=<Playwright依赖目录> node scripts/director-smoke.cjs` 在 Linux 本机 Chromium 的 1366、390 和 320 px 宽度通过。真实工作台接入本地模拟 API，检查 GB、RTSP 路径和主动发布、SRT、WHIP 选项，核对模拟请求、保存后回读、切换计时范围、取消分配再恢复和输出 ID 清空。一个 GB 目标同时服务两个虚拟通道，另一个来源复用该 ID 时，选项显示三条独立计时分支，详情标明主分支。单分支 GB 冲突含已停用注册、同协议跨主源与虚拟通道的发布 ID 冲突均在保存前提示。频道向导另验跨协议同名允许。此组验证表单和提示，实际计时、出流与解码见上方独立用例。

### 出现规则历史与跨进程恢复

本机定向 race 三轮覆盖上海当地跨日、最近十条事件、七天过期清理和设置开关时保留直播时钟。私有文档只包含规则摘要、时间、计数和枚举。真实 CLI 续计用例启用历史后，第二次启动实收 41 张摄像机、12 张插播、8 张恢复画面，最长相邻间隔 1.085 秒。第三次启动通过认证状态读回一条激活和一条自然结束，今日计数及直播次数上限均保留。[设置与接口](scene-director.md#跨重启保留规则记录)

`TestVirtualSourceBrowserAgainstLiveGateway/signals_and_live_program` 在 Linux、Chromium 1366/390/320 px 实测保存、应用、留存开关与历史状态读回。六种运维操作和样本比较均在同一网关执行。混排共 110 张，67 张合成摄像机图像全部不同，首张 264 ms，最长 737 ms，逐帧核对遮罩，约 2.085 秒后释放。另验 H.265 运动测试图连续变化 16 张。

## GB 运行时点播策略

- `TestGBPlaybackValidatesWholeBatch` 和 HTTP 回归覆盖目标身份冲突、重复、跨来源、过期版本、并发编辑、只读及跨站拒绝。错误批次不更改已验证目标，临时操作不写 YAML。主来源和独立虚拟来源的选择范围分离。
- 本机 SIP/RTP 覆盖主通道、共享虚拟通道和等待 ACK 的资源释放、旧 BYE 返回 481、暂停时新 INVITE 返回 480、稳定 REGISTER Call-ID 与下一条 CSeq、心跳及 Catalog。双目标中未选目标的 RTP 序号、时间戳和变化负载持续。定向 GB race 三轮共 15 项，HTTP race 三轮共 33 项。
- `STREAMBRIDGE_GB_PLAYBACK_BROWSER=1 NODE_PATH=<Playwright 依赖目录> go test ./internal/editor -run '^TestGBPlaybackBrowserAgainstLiveGateway$' -count=1` 使用本机 fake registrar 和真实网关。Chrome 1366×900、390×844 两轮核对键盘与触摸、表单、焦点、批量选中、默认恢复、409 冲突及只读视图。此组为本机测试。

## 2026-12-30 · 4K 输入与 GB 全屏插播

`TestGB4KVideoInsertion` 使用合成 RTSP 摄像机、真实 Gateway 和回环 SIP/TCP 接收端。输入为 H.264 High、3840×2160、25 fps、GOP 50、约 14.90 Mbit/s 和 8 kHz 单声道 G.711 A-law。插播素材为 1280×720、25 fps、9.12 秒、GOP 100、150 个 B 帧及 AAC。接收端从 TCP 读取 RTP/PS，用 FFmpeg 解码后逐帧核对画面变化与遮罩，校验 SSRC、连续 RTP 序列和递增音视频时间戳。测试明确执行一次 RTSP PLAY 和一次 ACK 建立的 GB 点播，有限插播到 EOF 后沿用插播时的编码器并恢复摄像机音轨，BYE 后 TCP 关闭、RTSP 会话与子进程回零。

Linux amd64、i7-10700K、Go 1.27.5、FFmpeg 4.4.2 复测八组，耗时约 124 秒。「末尾缩放」在输入画布上插播和遮罩，再缩至输出尺寸。「前置缩放」先使用显式 `resize` 图层，视频和遮罩在输出尺寸工作。CPU 按单核 100% 计算，CPU 和子进程 RSS 按约一秒间隔采样，表中平均、采样峰值与 RSS 均取插播期间。

| 输出 | 缩放 | 实际解码 / 内容变化 | 插播最大收帧间隔 | EOF 收帧间隔 / PTS 差 | CPU 平均 / 峰值 | RSS 峰值 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 720p / 8 fps | 末尾 | 73 / 72 | 193 ms | 263 / 160 ms | 49.5% / 53.9% | 180.70 MiB |
| 720p / 8 fps | 前置 | 73 / 72 | 183 ms | 278 / 160 ms | 42.6% / 46.2% | 122.05 MiB |
| 720p / 25 fps | 末尾 | 228 / 227 | 60 ms | 72 / 40 ms | 60.0% / 65.9% | 180.25 MiB |
| 720p / 25 fps | 前置 | 228 / 227 | 66 ms | 87 / 40 ms | 49.7% / 52.2% | 121.96 MiB |
| 1080p / 8 fps | 末尾 | 73 / 72 | 163 ms | 276 / 160 ms | 51.7% / 56.1% | 202.77 MiB |
| 1080p / 8 fps | 前置 | 73 / 72 | 177 ms | 264 / 160 ms | 47.3% / 52.2% | 151.75 MiB |
| 1080p / 25 fps | 末尾 | 228 / 227 | 48 ms | 75 / 40 ms | 70.8% / 77.4% | 202.49 MiB |
| 1080p / 25 fps | 前置 | 228 / 227 | 56 ms | 80 / 40 ms | 59.0% / 66.3% | 151.42 MiB |

- 八组输入队列无溢出。25 fps 插播触发至首张素材画面为 1.63–1.66 秒，其中约 1.46 秒等待输入 IDR，编码器启动约 44–90 ms，启动至首个编码输出约 106–127 ms。8 fps 触发发生在另一 GOP 相位，触发至首画面为 0.49–0.56 秒。这两组的触发时延受各自触发点影响。
- 25 fps 每次 EOF 后首个相机帧的 PTS 与前帧相差 40 ms。8 fps 从 25 fps 输入选帧，最大相邻 PTS 差为 160 ms，EOF 墙钟间隔约 263–278 ms，超过首轮采用的 250 ms 统一门槛。复测采用与源帧格对齐的两帧收帧预算 320 ms，并单独限制 EOF PTS 差为 160 ms。8 fps 的恢复体感待现场跟踪。
- 插播期间每组 456–458 个音频包，最大相邻音频 RTP PTS 差 20.5 ms。临近视频帧有对齐的音频 RTP 时点。浏览器解码、主观口型同步和现场接收端持续播放另验。测试进程的 RSS 包含合成摄像机、收包和解码样本，表中单列 FFmpeg 子进程。
- 前置缩放降低子进程峰值 RSS 约 51–59 MiB，平均 CPU 少 4.4–11.8 个百分点。输入仍需解码 4K。调整层顺序时按新画布重算坐标并核对遮罩。[场景配置示例](scene-director.md#4k-来源的前置缩放)

同一主机使用 FFmpeg 8.0.1-3ubuntu2 再跑八组，均通过 H.264 输出尺寸探测、连续解码和队列检查。25 fps 最大素材收帧间隔 69 ms，EOF 最大 87 ms。8 fps 最大素材收帧间隔 192 ms，EOF 最大 289 ms。此构建的 720p/25 fps 插播平均 CPU 为末尾 95.1%、前置 63.8%，采样 RSS 峰值分别为 420.13 MiB、156.98 MiB。1080p/25 fps 为 112.9%、92.9% 和 434.68 MiB、220.95 MiB。四组前置缩放比同配置末尾缩放少约 214–304 MiB RSS、平均 CPU 少 6.5–31.3 个百分点。资源预算应按现场 FFmpeg 构建及设备分别核对。

### HEVC Main10 输入

`TestGB4KHEVCVideoInsertion` 在同一 Linux 主机上用合成 HEVC Main10 替换 H.264 摄像机。输入 3840×2160、25 fps、GOP 50，样本有 32 个 B 帧和 32 个 PTS 相对上一访问单元回退的情况。平均 26.67 Mbit/s，200 ms 窗口峰值 33.38–33.41 Mbit/s，最大访问单元 221.9–222.6 KiB。假摄像机按 DTS 顺序发送 RTP，RTP 时间戳取 PTS。回环接收端从同一 TCP 对话解码 H.264，检查 SSRC、连续序号、出帧内容和遮罩，验证 G.711 A-law 素材音轨在 EOF 后切回摄像机音轨，以及 BYE 后连接、输入订阅和 FFmpeg 回收。

FFmpeg 8.0.1-3ubuntu2 完整矩阵 8/8 通过，耗时 127.28 秒。四组 25 fps 各解码 228 帧、画面变化 227 次，素材最长收帧间隔 80.0 ms，EOF 最大收帧间隔 / PTS 差为 86.2 / 40 ms。每组收到 456 个素材音频包，最大相邻音频 PTS 差 20 ms。四组 8 fps 各解码 73 帧、变化 72 次，素材最长间隔 177.7 ms，EOF 最大 281.3 / 160 ms。

| 25 fps 输出 | 8.0.1 末尾缩放 CPU 平均 / RSS 峰值 | 8.0.1 前置缩放 CPU 平均 / RSS 峰值 | 4.4.2 空档复测末尾缩放 CPU 平均 / RSS 峰值 | 4.4.2 空档复测前置缩放 CPU 平均 / RSS 峰值 |
| --- | ---: | ---: | ---: | ---: |
| 720p | 242.5% / 552.46 MiB | 109.2% / 313.64 MiB | 196.4% / 333.63 MiB | 108.5% / 266.19 MiB |
| 1080p | 250.0% / 566.43 MiB | 140.9% / 357.10 MiB | 195.4% / 349.20 MiB | 125.7% / 287.59 MiB |

CPU 按单核 100% 计算。表中为插播期间约每秒采样的 FFmpeg 子进程数据。测试进程另含合成源、接收和解码缓冲。前置 `resize` 降低后续图层处理分辨率，输入仍需解码 4K。

- FFmpeg 4.4.2 完整矩阵在另一路 FFmpeg 活动期间完成，128.86 秒内 5/8 通过。四组 8 fps 全过，素材最长 176.3 ms，EOF 最长 272.7 ms。1080p/25 fps 前置组解码 228 帧，素材 / EOF 最长间隔为 56.8 / 80.2 ms。
- 同批 720p/25 fps 末尾组解码 184 帧，素材最长间隔 235.4 ms，EOF PTS 差 160 ms。720p/25 fps 前置组解码 225 帧，EOF 间隔 345.0 ms、PTS 差 160 ms。两组均超过 EOF 的 40 ms PTS 门槛。1080p/25 fps 末尾组解码 173 帧，实收 18.83 fps，低于 20 fps 门槛。三组均无 RTSP 丢包或输入队列溢出。4K 处理在累积约 120 ms 滞后时可在解码后自适应选帧。
- 同版 FFmpeg 空档复测四组 25 fps 均过，耗时 63.46 秒，EOF 实测 51–80 ms、PTS 差均为 40 ms。720p / 1080p 前置组各解码 228 帧，素材最长间隔 49.7 / 56.0 ms。两组末尾缩放分别解码 217 / 199 帧，实收 23.73 / 21.59 fps，最长 75.0 / 75.3 ms。
- FFmpeg 4.4.2 定向 race 通过 HEVC 和 AVC 的 720p/25 fps 前置缩放，以及普通有限插播。HEVC 输入 309 帧，最长收帧间隔 46 ms，零丢包、超限和重连。素材解码 228 帧、变化 227 次，最长间隔 88.0 ms，EOF 收帧间隔 / PTS 差 82.7 / 40 ms。

以上各组均为合成 RTSP、回环 SIP/TCP 和本机解码结果。真实 Windows、摄像机输出、平台再封装、浏览器解码、长时趋势及主观音画同步仍需验证。

专项测试应独立运行，通过 `PATH` 选择同一构建的 `ffmpeg` 和 `ffprobe`。对应编码器需要 `libx264` 和 `libx265`。默认 CI 无该负载。最后一条命令只运行 HEVC 的四组 25 fps。

```bash
STREAMBRIDGE_TEST_GB_4K=1 go test -p 1 -count=1 -timeout=6m -v ./internal/app -run '^TestGB4KVideoInsertion$'
STREAMBRIDGE_TEST_GB_4K=1 go test -p 1 -count=1 -timeout=6m -v ./internal/app -run '^TestGB4KHEVCVideoInsertion$'
STREAMBRIDGE_TEST_GB_4K=1 go test -p 1 -count=1 -timeout=4m -v ./internal/app -run '^TestGB4KHEVCVideoInsertion$/^.*p$/^25fps$'
```

同版 FFmpeg 还通过既有 720p/1080p 单次播放、循环混音四组合，以及 `TestGBFiniteVideoInsertionKeepsDecodableTCPDialog` 的 race 回归。

## 2026-12-30 · 有限插播在播编辑

- `TestGBFiniteVideoInsertionResumesAfterLiveEdit` 和 `TestGBTimedDirectorVideoResumesAndLeavesSceneActive` 使用同一 ACKed SIP Dialog、同一 TCP RTP/PS 和一次 RTSP PLAY。接收端解码 H.264，核对编辑后的图层、续播素材的实际像素、恢复后的摄像机画面与加宽遮罩。G.711 音调区分编辑前、续播和恢复音轨。带 TTL 的导演动作在素材 EOF 后依旧活动。运行态素材引用自动释放，BYE 后 TCP、输入订阅和 FFmpeg 回收。
- Linux amd64、Go 1.27.5、FFmpeg 4.4.2 和 8.0.1 两版通过。两条用例均在素材 2.00 秒处续播，保留原 3.80 秒 EOF。4.4.2 在编辑到新画面之间观测到约 554–556 ms 的最长间隔，8.0.1 为 523–526 ms。EOF 恢复画面的间隔约 81–83 ms。续播首个 G.711 包与视频的 RTP PTS 差为 0 ms。这里报告的是发送时间线和本机收帧间隔；现场解码、主观同步和不同 GOP 下的等待需要单独验证。
- `TestFiniteVFRVideoResumesFromSourceClock` 覆盖带 B 帧的可变帧率和非零素材 PTS。两版 FFmpeg 在 MKV 的 240、720 ms 偏移和 TS 的 720 ms 偏移输出正确画面。在起始帧跨过 EOF 且已删旧素材时直接恢复有遮罩的摄像机。四组的首个音频包 PTS 偏差均为 0 ms，最大音频间隔 20 ms。TS 从头解码到偏移的代价随素材与偏移增长，本组未测长片 CPU/RSS。
- `TestFiniteVideoVersionPinKeepsPlayingPixelsAndUsesNextClip` 实际解码确认自然 EOF、回退画面遮罩及下次激活采用新素材。`TestTimedDirectorVideoActivationSurvivesRenewalAndRestartsAfterCancel` 验证同族换版、续期、取消与重触发。相关 app/filter 定向 race 已通过。本段为合成媒体与回环接收端结果。

- `TestDirectorBrowserAgainstLiveGateway` 使用本机 Standard 网关、合成 H.264 RTSP 输入和 Chromium，完成场景保存应用、MP4 上传与 EOF 恢复、温度工作流插播和数字放大遮罩。测试期间滤镜 RTSP 收到 623 个可解码访问单元、520 个不同载荷，最大收帧间隔 876 ms。浏览器温度插播期间记录 17 帧画面变化，最大间隔 306 ms。六次浏览器预览请求关闭，离页后后端预览请求归零，页面错误为零。Standard 全仓普通与 race、Lite/Lite-Web 全仓 race 和 `go vet ./...` 均通过。

## 2026-12-30 · 场景工作区滚动回归

- `scripts/director-smoke.cjs` 使用本机 Chromium、真实嵌入页面、状态化 fake API 与变化中的 MJPEG 帧通过。覆盖 1366×900、1600×1100、1366×649、1092×720、768×844、390×844、320×844，验证场景列表、编辑画布、属性、图层条和事件历史的滚动边界，关键帧属性焦点、数字输入滚轮、触屏、预览请求取消和页面错误。页面无水平溢出，预览读者离页回收，浏览器错误为零。
- 浏览器回归先发现关键帧属性按钮在面板接近视口边缘时会调用普通 `focus()`，导致整页滚动；现对可滚动属性面板使用 `preventScroll` 并仅调整面板位置。数字输入框上的滚轮原先会改变字段值，现拦截原生步进并把滚动传给属性面板，焦点保持。
- `PATH=/tmp/deva-toolchains/go1.27.5/bin:$PATH go test ./internal/config ./internal/assets ./internal/app ./internal/editor ./internal/filter` 为 810 项通过。相同包 `go test -race` 为 814 项通过。此为本轮定向范围，不替代全仓 Standard/Lite/Lite-Web、vet、跨平台构建或完整打包验收。

## 整组工作流文件部署

- `TestWorkflowDeploymentSharesCurrentRevision` 覆盖只校验不写入、发布与 Web 共用修订、旧版本冲突、显式启用、重启持久、更新后原子发布和回滚。`TestWorkflowDeploymentWatcherRejectsInvalidUpdateAndRecovers` 核对连续两个周期的无效文件保留磁盘和内存中的旧定义，并在有效替换后恢复。目录和文件权限、Unix 链接、素材根隔离及 2 MiB 上限通过定向 race。Windows amd64 与 macOS arm64 为本机交叉构建。
- `scripts/workflow-smoke.cjs` 在本机 Standard 网关与 Chrome 1366、390 px 验证运行时 HTTP 触发、同名热发布、无效内容状态、配置回读、需重启提示，以及实际重启后启用新文件。无横向溢出或浏览器异常。现场复测待验。[操作说明](workflows.md#通过网关-yaml-部署整组工作流)
- Linux amd64 i7-10700K 三轮基准读取 2 MiB 不变文件，轮询约 4.14–4.18 ms，分配 2410–2411 B 和 28 次操作。监视模式只保留一个 8 KiB 摘要缓冲，轮询间隔两秒。未声明文件时无轮询和额外缓冲。

## v0.9.37-dev · 工作台、巡检与兼容性

- Go 1.26.0 复现了闰年末尾排程跳过当天的问题。修复兼容了时区数据库延伸规则的非前进边界，覆盖纽约跨 UTC 年份、悉尼夏令时、历史跳时、跨夜与日期例外。排程微基准保持零分配。无 FFmpeg 的直播预览先验证来源和会话上限，查到来源后返回 503 并归还预留名额。Standard、Lite、Lite-Web 定向测试通过。
- 本机使用 CI 同版 FFmpeg 8.0.1-3ubuntu2，拼接保持实际时隙和精确画面。x264 使用配置帧率计算码率，5 fps 输入在 10 fps 拼接仍保留空时隙。场景插播混音在相机音频晚到时复用 80 ms 等待窗；素材循环混音 10/10，每轮 70 帧，最长画面间隔 53 ms，音频 PTS 间隔 20 ms，活动音画差最高 50 ms，单编码器。13 种播放组合及 4 项定向 race 通过。本机使用合成视频和音频。
- Chrome 1366×900、390×844 实测桌面品牌入口及两个独立 Logo 的上传、预览、保存和回读，核对状态文字、滚动定位和工作流节点库文字边界。窄屏能区分未保存、待应用和需重启。方案包 v2 使用两套本机网关验证图片、视频、配置和暂停工作流的迁移。
- Chrome 138 对实际嵌入的「网络与日志」页面检查 1366、980、390、320 px，浅色、深色与新增 MQTT 客户端和 Webhook 接收方均无横向溢出。1366 px 的日志面板从 219 px 收至 89 px。390 px 编辑后工具栏从 103 px 增至 127 px，分区导航随之下移，RTP 端口保持并排。
- `scripts/editor-smoke.cjs` 通过桌面、移动与只读回归，验证四个分区、Webhook 快捷跳转、焦点落点及改动保留。`scripts/workflow-smoke.cjs` 在实际本机网关验证 MQTT、Webhook 保存、环境变量引用保留及重启后回读。`scripts/variable-persistence-smoke.cjs` 验证自动化设置的需重启状态、回读与重启持久性。
- 实时控制台本机实际 H.264 测试覆盖 1366、390、320 px，验证不同账号与画面独立预置、巡航顺序、键盘、清除与存储不可用回退。测试期间有 22 次画面变化，包含主动切换和重开的最大间隔为 1401 ms。保存和巡航未额外开启预览、滤镜或 RTSP 拉流。[实时控制台验收](live-console.md#验收)
- 多节点巡检兼容固定维护码和独立只读码，能核对实际角色及数据范围。回环测试使用三类实际网关授权，另测 66 节点及 32 并发上限。Observer 报告只包含授权画面计数。离线升级可以先试运行，有效 Linux 安装包已完成预检、替换及回滚哈希对照。[多节点巡检](https://github.com/Timskt/StreamBridge/tree/main/tools/fleet) · [离线升级](update.md#离线安装包与试运行)

## 分流历史和录像读回

- `TestMediaAccountGrantValidation` 与 `TestMediaAccountGrantsAndHistoryRoutes` 覆盖只授历史的监看账号、观察员及服务账号的旧行为、精确 ID、单值参数、账号可见状态与并发上限。`TestCompletedRecordingCatalogOrderAndBoundaries`、`TestCompletedRecordingRejectsLinksAndChangedDirectory` 和 `TestCompletedRecordingRejectsHardLinks` 覆盖游标文件已删除、路径替换、链接、未完成文件、已打开录像在删除后仍可读。
- `TestScopedMediaArchiveAgainstLocalGateway` 用本机合成 RTSP、真实网关、录像器、FFmpeg 与 Chrome 完成两轮 race。每轮只拉取一次 RTSP。原画历史分别解码 54、64 张不同的 320×180 帧，虚拟通道完整录像分别解码 20、30 张不同的 160×100 帧。虚拟录像与磁盘逐字节一致。权限测试覆盖范围下载、并发和父级源拒绝。中断 24 MiB 背压下载释放传输名额。
- Chromium 1366×900 和 390×844 都下载了完整 PS，SHA-256 与已解码录像一致。Esc 与触屏关闭均归还焦点。两轮局域网 HTTP 历史预览各解码 7 帧、6 次像素变化，绘制间隔最高 207 ms。退出后回放请求归零。Windows/amd64 网关与测试程序交叉编译通过。Windows 现场文件保留、浏览器和平台另验。

`STREAMBRIDGE_MEDIA_ARCHIVE=1 go test ./internal/editor -run TestScopedMediaArchiveAgainstLocalGateway -v` 仅运行媒体与 HTTP 接口。在具有本机 Chromium、playwright-core 与 FFmpeg 的环境中，设置 `STREAMBRIDGE_MEDIA_ARCHIVE_BROWSER=1`、`STREAMBRIDGE_TEST_BROWSER`、`NODE_PATH` 可运行浏览器两种视口组。

## v0.9.36-dev · 打包与 Windows Standard

- Go 1.27.5 下完成冻结源码的 Standard、Standard race、Lite race、Lite-Web race、vet、JavaScript 语法和 FreeRTOS C11 主机原型。完成 7 个 Chrome smoke 和 2 个真实本机网关浏览器用例。29 个视觉与音轨顶层用例均运行。两轮本机 H.264 / G.711 点播共 16 通，960 帧内容逐帧匹配，最长接收间隔 46.25 ms。
- Linux amd64 / arm64 / ARMv7、Windows amd64、macOS amd64 / arm64 各有 Standard、Lite、Lite-Web，共 18 包，SHA-256、CycloneDX SBOM、清单及凭据审计通过。Windows Standard ZIP 的 SHA-256 为 `6cfeed0443dfbaea3163a4d3c75848be73c99668a49aea8fc3451367e86844d5`。
- Windows Standard 由 v0.9.35-dev 更新至 v0.9.36-dev，切换前在播会话和预览均为零。保留旧二进制备份，运行文件 SHA-256 `afd4206e644523546622bc60e307d891ab1b8bc365fb198d9e20336875835492` 与安装包一致。开机任务已启用且运行，监听 `0.0.0.0:18080`，首页返回 200、匿名状态 API 返回 401，原 Web 登录与网关配置文件哈希一致。应用后 H.264 来源以约 25 fps 增长，GB 119 已注册。现场 GB 接收端连续解码仍待证据。
- 现场 LAN HTTP Chrome 使用原固定登录码。1366×900 预览 960×540，首帧 2325 ms，125 帧、105 次像素变化，应用记录的最大绘制间隔 536 ms。390×844 预览 480×270，首帧 1326 ms，61 帧、60 次像素变化，最大绘制间隔 412 ms。两组各开启及释放一个 HTTP 请求。两个视口均无横向溢出，品牌设置、实时控制台、素材库与脚本工作室入口可见。随后采样预览 FFmpeg 为零。
- 五次自然 GB TCP 点播各成功写出 223–235 帧，INVITE 到首帧 538–2716 ms，稳态最大相邻写帧间隔 189 ms，队列溢出均为零，全部由对端结束。平台接收端的连续解码与音画同步仍待确认。
- 现场资源采样因 SSH 中断而有缺点。运行 929–1740 秒的无 FFmpeg 样本中，工作集 26.7–28.0 MiB，私有提交量 58.8–60.4 MiB，最近一轮 GC 存活堆约 3.36–3.79 MiB。运行 2347 秒时工作集 26.1 MiB、私有提交量 59.8 MiB、GC 存活堆 3.43 MiB。预览窗口内 FFmpeg 工作集单独观测到 259 MiB，结束后子进程归零。完整 Windows 冷空闲与组合长测另验。
- 冻结源码提交 `a568f83` 已推送 GitHub main。GitHub Actions 的构建、校验和和 Windows 用例通过，三个 Linux 测试版型在 Go 1.26 的排程、无 FFmpeg 预览及较新版 FFmpeg 的混音/拼接问题上有失败。修复与重跑见后续版本。[原始运行](https://github.com/Timskt/StreamBridge/actions/runs/52620391607)

## v0.9.36-dev · 媒体、界面与持续运行

- `TestDirectorBrowserAgainstLiveGateway` 通过。本机合成 H.264、实际网关和 Chrome 检验在播保存、MP4 插播播放到结束、到期与取消恢复、基础遮罩和数字视角。主预览 132 帧，最长间隔 1600 ms。中断后重新发起请求用时 260 ms，6 个请求全部关闭，后台预览处理器归零。并行滤镜 RTSP 收到 503 个访问单元，共 474 个不同载荷，最大间隔 1534 ms。该用例主动中断解码并对预览施加压力，持续出画与停顿分别记录。
- GB 本机回环定向 race 连跑五次。覆盖 REGISTER 稳定 Call-ID、Digest 递增 CSeq、423、续期，另测 INVITE/ACK 的 CSeq 0、BYE、完整事务 CANCEL、重传 tag 和过期清理、主与虚拟通道对话隔离、热换绑 RTP 连续和 Catalog 一致。Linux 700 通回收复测回到 10 FD 与 6 协程。35 分钟 42,000 通弱网及组合负载、冷空闲、源码与工具版本见[性能长测](performance-soak.md)。
- Chrome 在 1366×900、390×844、320×568 复核来源、GB/RTSP/SRT/WHIP、网络参数和滤镜预设。每组输出焦点回归均通过，页面无横向溢出。核对配置保存与回读、虚拟通道内主动 RTSP 的环境引用和保留敏感字段、窄屏搜索和新增模板。主动发布接收端在协议用例中另验。
- Chrome 工作台编辑模式验证来源、拼接、录像、RTSP 拉流与主动发布、SRT、WHIP 独立暂停、恢复和 YAML 回读。恢复上层时保留下层的独立暂停，环境变量引用仍保留。浏览器证据覆盖配置流程，运行态由以下本机回环用例验证。
- Standard 定向 race 连跑三轮，Lite 与 Lite-Web 各一轮。拼接暂停在来源仍有其他用途时释放依赖并保留配置，恢复后可再次订阅。虚拟通道独立暂停录像时仍可预览，暂停整个通道时结束旧预览。录像恢复后两次事件生成有效 PS 文件。模拟 SRT 接收端收到多个 MPEG-TS 包，暂停关闭原连接，恢复再接收。主动 RTSP 发布与拉流路径各自暂停时，另一方向的在播会话保持 RTP 序号、时间戳及载荷连续。
- Standard 的 TestGatewayWHIPPausesAndResumesLiveRTP 连跑三轮。每轮由运行中网关连接本机 Pion 接收端，暂停关闭 SDP 资源，恢复后新建资源。暂停前与恢复后各解码四张不同的 H.264 画面，稳态 RTP 间隔 9000 ticks，帧到达最大间隔 100–102 ms。停用后观察 250 ms 无媒体包。本用例为无音轨合成源，真实接收端及安装包另验。
- Chrome 在 1366×900 和 390×844 验证 GB 目标单独切换、批量确认与取消、停用状态、时段保留及主来源和虚拟通道的保存回读。脱敏 YAML 导出、上传、预检、取消、外部修订冲突、重新加载后保存和焦点恢复均已本机验证。Standard 与 Lite-Web 的 YAML/方案包定向 race 各通过 13 项，覆盖鉴权、同源、大小限制、错误脱敏、严格 YAML、保存与运行配置判定。此组为本机工作台证据，现场接收端另验。
- CI 同款 29 个视觉和音轨顶层用例均执行并通过。循环素材样本含短音轨、MP4/MKV/TS 及四种音轨策略，持续供帧期最大音画差 40–50 ms，最大帧间隔 60 ms。此组测试画面 160×96、20 fps，实时 FFmpeg 进程工作集约 51–52 MiB，撤订阅后进程、队列和暂存文件回收。
- Linux amd64 以 1 Hz 记录冷空闲 30 分钟，RSS 从 18.85 到 21.91 MiB，私有驻留页从 3.24 到 5.55 MiB，超过冷启动上方 25% 的私有页预算。组合负载持续 1,850.84 秒，10/10 轮均回到 9 FD、3 socket、12 协程和 0 FFmpeg。三个接收路径最长画面更新间隔 111、479、610 ms。第十轮回收时私有页由前九轮的 8.01–8.60 MiB 升到 10.72 MiB，需延长采样。Windows 本机与现场长测待验，复测命令见[资源长测](performance-soak.md#资源采样与回收复测)。
- `TestVirtualChannelsEndpointKeepsSharedSnapshotImmutable` 在旧实现可复现重复目标。修复后虚拟通道目录定向 race 在 Standard 五轮与 Lite-Web 两轮通过，连续和并发查询目录不会改写监控快照及诊断历史。
- 窄屏场景热点采用视频画幅尺寸，视口和实际画布尺寸变化会更新命中区域及留黑偏移。场景浏览器回归验证固定隐私顺序、运行时持续预览、320/390/768 px 的页面尺寸和热点边界。局域网与 HTTPS 实时控制台的本机媒体数据单列。[实时控制台](live-console.md#验收)
- 录像启停的应用回归等待已完成文件。对旧超时样本的文件同步追踪显示事件已写入预录与后录字节，文件和目录同步耗时会占用一秒后录窗之外的时间。复测保留真实磁盘同步、事件错误检查及暂停后文件核对。
- Linux 一小时冷空闲与组合长测均完成。组合最长画面更新间隔为 110/482/617 ms，33,640 张滤镜和预览帧的遮罩哨点通过。私有页阶跃可由同 inode 只读映射转为私有解释。冷启动私有页预算和 Windows 工作集仍需独立验收。[资源长测](performance-soak.md#一小时冷空闲与二十轮组合复测)

## v0.9.36-dev · 变量中心与工作流本机验收

2027-01-01，变量观察保留当前页命名空间的最近已确认游标，自动重试耗尽后可手动续读。`scripts/variables-smoke.cjs` 用 Chrome 138 在 1440×1100、390×844 验证断开的响应、503、四次退避、精确游标、历史中断与淘汰、续读去重、草稿与滚动锚点，并核对取消 3 个观察、1 个普通历史读取及 1 个当前值读取。`TestVariablesHistoryWatchScopedAndIndependentOfDurableRevision` 与 `TestVariableNamespaceAPIObservationAndCancellation` 验证命名空间、精确序号、淘汰水位、重置和请求释放。Standard、Lite、Lite-Web 的相关 race 和 Windows amd64 交叉构建通过。此功能沿用现有历史上限与观察连接预算。

`scripts/workflow-smoke.cjs` 在本机 Standard 的 1366×900 和 390×844 视口，各对第一次长轮询注入一次 503，断线期间通过真实变量 API 递增，续读核对相同命名空间、epoch 和游标，确认当前值及历史精确回读。两种视口也通过已保存步骤复制、单步调试前后真实变量对照、参数精度、清除出口、撤销重做、四个脚本步骤的限制、重新连线及保存。`scripts/script-studio-smoke.cjs` 验证跨图脚本引用和阻止自引用。安装包及现场验证单独记录。

`scripts/script-studio-smoke.cjs` 在本机 Standard 网关和 Chrome 1366×900、390×844 通过，已接入 CI。测试覆盖四个模板、键盘补全、错误行定位、跨页面草稿、模拟无副作用、发布暂停、并发版本冲突、相邻节点和布局保留、隔离回放、全组恢复、过期与锁定清理。阈值节点覆盖表单、初始热状态模拟、连续冷热温度序列、重复事件、YAML 大整数、原状态回放和服务账号键级授权。MQTT 回环 broker 验证绑定账号的实际事件、滞回状态及后续动作，拒绝未绑定和仅有写授权的调用。定向 race 为 Standard 146 项、Lite 和 Lite-Web 各 84 项。

`BenchmarkWorkflowHysteresisEvent` 在 Linux amd64 i7-10700K、GOMAXPROCS=3 上跑三次，事件解码、阈值决策、单布尔状态的写入和输出构造合计 2106–2116 ns/op、1088 B/op、26 allocs/op。该微基准使用内存状态，网关叠字、磁盘快照、协议输入和视频编码在集成测试中分别测量。未启用或无事件时，阈值节点没有新增 worker、定时器或媒体路径开销。

扩展的 `TestDirectorBrowserAgainstLiveGateway` 用合成 H.264 输入及 Chrome 核查温度滞回、动态文字像素、高温触发 MP4 两段颜色、EOF 恢复、低温文字和隐私遮罩。温度阶段绘制 36 帧，最大帧间隔 1145 ms，复用同一预览请求。完整导演回归退出时 6 个预览请求均关闭，处理器归零，摄像机仅 1 次 PLAY。并行 RTSP 监看解析 548 个访问单元，其中 466 个载荷不同，最大间隔 978 ms。温度浏览器测试使用无音轨合成视频。音频另以 `TestSceneAudioPlayback` 等应用/滤镜组 16 项通过，覆盖摄像机延续、静音、素材音频、混音、循环和时间戳。该批结果来自本机，接收端、硬件及安装部署独立验收。

`go test -race ./internal/automation ./internal/editor -run 'Test(Variable|Workflow)' -count=1` 通过 119 项。`scripts/workflow-smoke.cjs` 用本机 Standard 网关和 Chrome 1366×900、390×844 检查节点库、画布连线、移动缩放和自动排列、节点属性表单切换及焦点恢复、调试与模拟、保存重载、暂停恢复、版本内坐标、YAML 导入导出、回放、认证 HTTP 防抖和周期任务。旧图省略变量命名空间时表单默认显示 `web`。变量快照已验证能跨网关进程重启回读。MQTT 仅使用占位配置验证授权与回读，实际 broker 待验。

`scripts/variables-smoke.cjs` 在 Chrome 1440×1100、390×844 模拟变量 API，验证命名空间、搜索、选中详情和 TTL、草稿保护、冲突、过期删除及请求取消。单次 smoke 共 53 次调用，其中 1 个待决读取及 2 个观察请求在导航或锁定时取消。`workflow-smoke.cjs` 在本机网关验证详情与同一行的值、类型和 TTL 同步更新、长整数精度、趋势和关联工作流跳转。人工核看了桌面画布、手机属性、桌面实时变量和手机列表截图。

新增工作流出现规则动作后，`go test -race ./internal/automation ./internal/editor ./internal/mqttclient -run 'Test(Variable|Workflow|IntegrationScene|MQTTWorkflow)' -count=1` 通过 140 项。前两个包在 Lite、Lite-Web 下使用 `Test(Variable|Workflow|IntegrationScene)` 各通过 81 项。覆盖规则 YAML 导入导出、拒绝动态和重复参数、HTTP/MQTT 逐分支权限、图改版后重新授权及准入检查零分配。`TestMQTTWorkflowBrokerToWebAndTTL` 使用 TCP 回环模拟 broker，实际网关订阅后接收一次带额外来源和事件字段的消息，按固定规则触发，再从导演接口核实活动状态和变量 TTL。

`workflow-smoke.cjs` 在桌面选择普通源，在手机选择虚拟通道，核对固定事件名、单步无副作用、键盘焦点、保存启用、HTTP 触发、状态回读及取消。虚拟通道使用独立的 `virtual-来源-通道` 运行标识。实际触发使用按需回环源，调度状态和媒体像素分别验收。

实时观察由操作员开启，每页至多一个观察长轮询，列表刷新按 350 ms 合并。在列表请求中，JSON 值摘要每项最多 96 字节。图坐标只参与版本存储和浏览器布局，两页均无新增媒体处理、默认后台任务或 FFmpeg 进程。本节记录源码和本机回归。安装包、Windows 部署和现场验收另记。

整组工作流 YAML 用 TestWorkflowSetYAMLRoundTrip 和 TestWorkflowSetYAMLChecksAccessAndInvalidPayload 验证预检只读、精确数值、权限、冲突、原子应用、暂停和重开读回。Chrome 1366×900 和 390×844 覆盖下载、预检、取消保留草稿、并发冲突重试、应用及恢复版本。

每个 MQTT 客户端和 Webhook 接收方可独立暂停，配置于重启后生效。TestDisabledMQTTAndWebhookRetainEnvironmentReferences 验证暂停条目保留引用、缺少变量仍可运行、恢复时解析。TestMQTTWorkflowBrokerToWebAndTTL 用回环 broker 验证启用客户端收取事件，同一进程的暂停客户端未连接。TestWebhookDisabledReceiverKeepsSlot 验证暂停主接收方和一个附加接收方不投递，其余接收方仍收到告警且原运行槽不移位。Standard 定向 race 连跑三次，Lite 与 Lite-Web 定向 race 各通过一轮。Chrome 桌面及手机验证开关、YAML 引用、重启提示，手机在重新启动的网关验证暂停状态和启用接收方容量。现场 broker 和接收方待验。

## v0.9.36-dev · 固定接收方工作流 Webhook

- `TestWorkflowWebhookLiveGatewayReceiptsAndPermissions` 使用本机 Standard 网关与环回 HTTP 接收端。核对固定 ID 和级别、仅指定的附加接收方收到通知、暂停与越权拒绝、按图修订检查授权、HTTP 与 MQTT 入口去重、签名以及 503 后重试 204。两次请求的正文、签名与回执一致。模拟和隔离回放未发出请求。
- `TestWorkflowWebhookQueueAndShutdown` 验证有界入队、队满拒绝和关停回收。`TestWorkflowWebhookSpoolReceiptAndRevocation` 验证重启补发保持回执，撤销许可后停止旧通知。`TestWebhookCloseRetiresOnlyItsReceiverConnection` 验证空闲 HTTP 连接回收。Linux amd64 i7-10700K、GOMAXPROCS=3 的入队微基准三轮为 1481–1527 ns/op、144 B/op、2 allocs/op，测量范围为单队列入队并取出。
- `scripts/workflow-smoke.cjs` 在 Chrome 1366×900 与 390×844 验证接收方 ID 和开关保存、重启回读、动作表单、模拟零投递及实际图触发。执行历史显示排队回执，运行状态用同一回执显示 HTTP 204。此组为本机证据，业务接收方、Windows 现场和发布包待单独验证。
- `go test -race ./internal/{webhook,config,app,automation,editor} -run 'Webhook|Workflow'` 在 Standard 通过 105 项，`-tags lite` 和 `-tags liteweb` 各通过 61 项。相关五包 `go vet` 和 `git diff --check` 通过。

## 可移植业务方案包 v2

- Linux amd64 上的 `TestSolutionBundleV2PreflightCommitAndApplyLive` 使用真实网关，覆盖预检零写入、配置和工作流修订冲突、同名异内容保护、已保存与运行状态分离、应用后引用和重复导入复用。
- `TestSolutionBundleV2FailedConfigSaveRollsBackAssetsAndGraphs` 在素材及工作流磁盘写入后模拟 YAML 历史提交失败，核对原配置和工作流原字节及素材目录无新增。无效 ZIP、签名 URL 与结构化凭据字段由独立用例检查。Standard 定向 race 通过 6 项，Lite-Web 定向 race 和 Lite 定向测试各通过 3 项，后两组保留 v1 覆盖。相关包 vet 和 git diff --check 通过。
- `scripts/bundle-v2-smoke.cjs` 在 Chrome 1366×900 与 390×844 分别从两台临时网关导出及导入合成 PNG 和 MP4。覆盖同名冲突、取消无写、暂停工作流回读、按目标监听地址应用配置，核对文件字节、环境引用和页面宽度。此组检查导入及应用配置，节目素材实际播放性能由独立媒体测试验收。已加入 Standard 浏览器 CI 步骤。
- 本机 Linux amd64 Standard 包通过脚本的校验和、SBOM、文件清单及凭据扫描。Windows 和真实业务素材仍需独立验证。[方案包与恢复](solution-bundles.md)

## v0.9.36-dev · 素材库本机验收

`go test -race ./internal/assets ./internal/editor -run 'Asset|Inventory' -count=1` 覆盖目录清单与计量、读权限和磁盘/运行配置引用保护。`scripts/asset-library-smoke.cjs` 使用本机 Standard Gateway 和合成素材，在 Chrome 1366×900 与 390×844 验证从全屏视频图层上传到独立素材库、搜索筛选、探测 320×180 视频、解码出连续两段不同颜色像素、按需生成缩略图、跳回引用、跨场景复用、解除引用后删除。离开素材详情时预览 Blob 释放。删除测试覆盖当前页面草稿、磁盘和运行状态。还核对了全局只读账号仅可浏览、手机返回与焦点恢复。

Playwright 自带 Chromium 复测通过。手机管理员从素材库直接上传 PNG，并分别复用为登录页 Logo 和滤镜图层。两个引用均可跳回对应编辑位置并恢复焦点。跨场景复用测试将两个场景放在不同滤镜模板中。当前每个模板最多可启用一个视频图层。本测试覆盖素材文件的浏览器解码。直播中的插播切入、音轨、恢复和会话连续性由场景媒体测试分别验收。新版素材库的 Windows 现场状态待验。

### 素材图带与关键帧索引

Standard 的 `scripts/asset-library-smoke.cjs` 默认包含图带回归。本机浏览器检查缩略图解码像素、按需请求、缓存和选段回读。Go 测试覆盖三种视频封装、时间基准、图片比例、摘要修订、资源限制、取消和清理。窄屏另验频道「全部」菜单、素材详情与选段焦点。频道综合回归记录了时段开窗的首次失败和同参数复测。[图带专项、运行命令及 30 轮资源采样](asset-storyboard.md#本机验收) · [频道时段联测](asset-storyboard.md#频道播放时段联测)

### 优化副本容量与按需清理

`go test -race ./internal/assets ./internal/editor -run 'Asset|Inventory' -count=1` 包含 `TestAssetOptimizationCleanupProtectedLifecycle` 和 `TestAssetOptimizationCleanupRequestProtection`。临时素材目录和真实 FFmpeg 成品覆盖登记跨编辑器重开、账单与回收精确字节数、FFprobe 不可用、未登记的同名副本、同大小内容篡改、外部符号链接、预检过期和配置修订变化。逐项核对已保存引用、素材版本、配置回滚历史、常规删除旁路及匿名、只读、跨域拒绝。

本机 Standard Gateway 和 Playwright Chromium 运行 `STREAMBRIDGE_ASSET_CLEANUP_ONLY=1 node scripts/asset-library-smoke.cjs <gateway>`。浏览器生成实际副本，账单读取目录用量、预计可回收及未登记文件，1366×900 下按 Esc 取消并检查焦点，320×844 和 390×844 下确认无横向溢出。手机取消后检查原副本仍在，再预检及确认删除，验证账单刷新和原件保留。只读账号可浏览素材，清理入口缺省。Lite、Lite-Web 网关与编辑器定向编译通过。优化副本在播锁的完整媒体压力、当前安装包及 Windows 实际文件系统另验。

## v0.9.35-dev · 本机操作与现场基线

Standard、race 各 25 包，Lite、Lite-Web race 各 20 包，vet 通过。随后新增素材目录与私有文件隔离检查，命令行定向 race 通过。editor-smoke 桌面、移动端和只读账号通过，含损坏图片和视频拒绝、重名保护、撤销重做与模板回读。18 包通过校验和、SBOM、凭据扫描。Windows Standard 可执行文件 SHA-256 为 74d5e8af0bdb554b9221b4cba5a3471965d435551e20b2951c6d5116a13f68c3。

本机 TestDirectorBrowserAgainstLiveGateway 使用合成 H.264、真实网关和 Chrome。在运行中的场景上传 48×40 PNG 并保存应用，检查连续两帧水印像素、基础遮罩、插播取消和超时恢复。一次运行中主窗口 114 帧，最大间隔 848 ms，RTSP 379 个访问单元，379 个不同载荷，最大间隔 746 ms。摄像机收到一次 PLAY，5 个预览请求全部关闭。

workflow-smoke 在 1366 和 390 px 下覆盖固定值语法错误跨节点保留、映射、模拟、启停、版本恢复、回放、调度、YAML 导入导出、MQTT 权限及网关重启。variables-smoke 在 1440 和 390 px 检查筛选、修订冲突、到期观察与退出取消。director-smoke 检查 17 类图层、素材选择、锁定与触发恢复。开关 38×22 px，滑块边长 16 px，两个状态左偏移 3 和 19 px，顶部均为 3 px。

现场切换到 v0.9.35-dev 前确认会话与 FFmpeg 归零。旧版运行 7709 秒时工作集 65.86 MiB、私有工作集 49.51 MiB、私有提交 62.21 MiB、GC 存活 3.97 MiB、286 句柄。旧版第 13 次点播再次在首帧 97566 字节处超时，第 25 次则在已发 18 帧后超时。两类故障需分别追踪。

Windows Standard 已备份更新并核对运行文件与包内 SHA-256 一致。开机任务运行，全部 IPv4 监听，匿名请求 401，目标已注册。第 11 秒输入 273 帧，第 251 秒 6274 帧。局域网 HTTP Chrome 390 px 首轮 61 帧、60 次变化、最长间隔 461 ms，桌面与手机顺序复测时手机 61 帧、60 次变化、最长间隔 699 ms，两个预览均已关闭，FFmpeg 归零。桌面帧数未保留，GB 接收端待验。

现场旧版 v0.9.34-dev 已观测的 12 次 TCP 点播中，10 次对端关闭，最长一次 322445 ms，3201 帧，最大间隔 192 ms。两次首关键帧分别为 103837 和 111895 字节，均只写出 97566 字节（3 个完整批次）后于 5000 ms 超时，完整帧为零。两次队列峰值均为 21 帧，TCP 窗口 64240 字节、累计重传 5184 字节、在途 14256 字节，RTT 36134 和 36216 µs。采样无法确定故障位置或接收端解码情况。

| 进程秒数 | 工作集 MiB | 私有工作集 MiB | 私有提交 MiB | GC 存活 MiB | 已归还 MiB | 句柄 |
|---:|---:|---:|---:|---:|---:|---:|
|595|71.02|47.18|60.00|3.34|6.12|271|
|718|71.29|47.46|60.26|3.36|10.02|275|
|888|71.52|47.67|60.38|3.32|9.83|275|
|1996|72.24|48.38|60.98|3.76|9.27|270|
|3816|73.19|49.33|61.84|3.80|8.60|292|

需要继续比较匹配负载和空闲期的回收基线。

## v0.9.34-dev · 点播写入与资源采样

Windows v0.9.33-dev 进程第 501 / 1100 / 1816 / 2629 秒，工作集分别为 30.15 / 75.12 / 74.25 / 67.88 MiB，私有提交量 62.07 / 64.06 / 65.01 / 64.12 MiB，Go 堆对象 5.84 / 8.90 / 7.45 / 6.51 MiB，句柄 285 / 286 / 291 / 286。第 1816 秒有一个 GB 会话和一个 FFmpeg。第 2629 秒会话归零，系统独立计数器给出私有工作集 48.46 MiB、峰值工作集 77.23 MiB。缺少启动时的私有工作集，尚不能确定最初增长来源。

旧版现场十次 TCP 点播均收到 ACK，连接在邀请后 72–77 ms 建立。四次写超时分别完整写出 5、0、1、1 帧，最长写入 5000 ms，队列峰值 21–23 帧。其余六次在对端关闭前写出 223、233、3408、286、233、235 帧，最长间隔 214、195、247、96、172、185 ms。平台解码和浏览器仍待验。

Linux amd64 TestTCPReceiverStopsReading 使用受限收发缓冲和停止读取的本机真实 TCP 连接。三轮 race 均在约五秒关闭并释放订阅。一次观测 2 MiB 关键帧仅写入 65044 / 2118124 字节，对端窗口 0，累计重传 162610 字节。TestOutputSessionTCPBackpressure、TestOutputSessionTCPStaleQueue、TestOutputSessionTCPWriteTimeout、TestRTPWriterTCPWriteErrors 同组通过。此故障注入不能确认现场成因。BenchmarkRTPWriter 的 TCP 256 B / 16 KiB / 128 KiB 为 1 / 1 / 5 次写入，零堆分配。BenchmarkResourceStatus 刷新 166–175 µs、890–893 B，缓存命中 42–44 ns、零分配。

Standard、race 各 25 包，Lite、Lite-Web race 各 20 包及 vet 通过。18 包通过 SHA-256、SBOM 和凭据特征检查。现场旧版第 3122 秒工作集 69.88 MiB、私有工作集 48.99 MiB、私有提交 63.77 MiB、286 句柄。确认点播与 FFmpeg 归零，备份后升级。Windows Standard 运行文件 SHA-256 a5f41b0dd79eec42bcec4089b1112cfcf89d47b8a9214db4e86966db996d21e0 与安装包一致。任务开机自启、监听全部 IPv4、匿名 401、已注册。第 9 秒摄像机 224 帧，工作集 65.48 MiB、私有工作集 41.65 MiB。第 29 秒 GC 存活 2.01 MiB，已归还堆页 5.34 MiB。

局域网 HTTP Chrome 同时开 1366 / 390 px 视口，960×540 / 480×270 首帧 1322 / 2324 ms，绘制 98 / 62 帧，内容变化 97 / 61 次，最大间隔 349 / 423 ms，两个请求均已关闭。第 85 秒输入 2124 帧，FFmpeg 归零，18 协程、267 句柄，工作集 70.11 MiB、私有提交 59.21 MiB、GC 存活 3.27 MiB、归还堆页 6.68 MiB。工作台私有工作集 46.27 MiB，独立 CIM 邻近采样 46.07 MiB。

## 预设像素率与浏览器分段计时（源码）

editor-smoke 选择 4K 30 fps，验证 360p 预设解码 248.8、编码 2.3 百万像素/秒，720p 预设编码 27.6，360p 输入不满足 720p 缩小图层时显示提示。局域网模拟流验证最长间隔三段计时。本机 TestDirectorBrowserAgainstLiveGateway 主窗口 107 帧，最长间隔 1000 ms，5 次请求全部回收。

## v0.9.33-dev · 兼容预览选帧

Standard 与 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet、桌面/手机/只读、18 包 SHA-256、版本、SBOM 和凭据审计通过。本机合成源 Chrome 在热切换中绘制 117 帧，最大间隔 1284 ms，五次预览请求全部释放。Windows Standard 已在空闲时备份更新，校验运行文件 SHA-256 21a8a72190f58448b4bccf42357e64f72ad4a77ff7990fb42c9f66ba05e1a311，开机任务运行，全部 IPv4 监听，匿名 401，目标注册成功。

现场 HTTP Chrome 390 / 1366 px 并行首帧 1196 / 1146 ms，变化 60 / 117 次，最长间隔 1006 / 1004 ms，对应网关间隔 274 / 169 ms。单桌面复测 122 帧，最长间隔 840 ms，对应网关间隔 126 ms。双桌面同画质复测各 122 帧、121 次变化，最长间隔 191 / 192 ms。五个请求均关闭。第 501 秒工作集 30.15 MiB、私有 62.07 MiB、堆 5.84 MiB、运行时 21.99 MiB、18 协程、285 句柄、5 套接字、无 FFmpeg，输入 12525 帧。浏览器接收与调度待细分，当前证据无法归因 GB 端。

TestPreviewEncodedCadence 以 libx264 和 libx265 生成 320×180 四秒样本，经过实际预览解码器和 multipart 解析，解码 JPEG 并比较采样像素。25 fps 输入两种编码均从 33 张修正为 32 张，1 fps 均为 4 张，无相邻重复图像。此测试使用文件速度输入，仅验证媒体时间与内容。

## 共享预览热切换（源码）

TestLiveMJPEGDiscardAfterMaskFlush 验证已排队、延迟到达和新版本 JPEG。TestDirectorBrowserAgainstLiveGateway 在本机合成 H.264 场景热切换中保持原请求。重建解码器后普通构建主窗口最大间隔 1400 ms，缩短裸流探测后一次测得 1142 ms，111 帧，五次请求均回收。滤镜 RTSP 372 个访问单元、367 个不同载荷、最大间隔 837 ms。单轮对照受关键帧等待影响。H.265 现场待验。

## v0.9.32-dev · 并发预览

提交 c797e7f。Standard 与 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet、Chrome 桌面/手机/只读通过。18 包版本、校验和、SBOM 与凭据审计通过。Windows Standard 空闲时备份切换，运行文件 SHA-256 44f4f5f57fc2375816f52d336db1b611c5df1352a3159933aa9b735fb1f4f09e，开机任务运行、全部 IPv4 监听、匿名 401、目标注册成功。

现场 HTTP Chrome 两轮并发，每窗口约 15 秒。390 / 1366 px 首帧 2299 / 2337 ms，绘制 62 / 122 帧、变化 61 / 121 次，最长间隔 408 / 292 ms，手机记录一次慢绘制。两个不同画质使用两个 FFmpeg。双桌面同画质共享一个 FFmpeg，首帧 1217 / 1334 ms，各 121 帧、变化 120 次，最长间隔 245 / 243 ms。四个请求均关闭，无页面错误。第 91 秒 2274 帧，工作集 26.80 MiB、私有 59.76 MiB、堆 2.95 MiB、运行时 22.50 MiB、18 协程、284 句柄、22 线程、5 套接字、FFmpeg 归零。采样时无 GB 会话，接收端解码和长期资源增长待验。

TestLiveMJPEGSharing、TestLiveMJPEGSlowViewer 覆盖同源共享、不同输出隔离、单独降速、8 连接与 2 进程上限、先加入者离开、慢读者淘汰及大缓冲释放。本机 TestDirectorBrowserAgainstLiveGateway 合成 H.264 RTSP 经真实网关进入两个 Chrome 窗口。同画质两连接一进程，副窗口改为 390 px 并开启节流后两进程，遮罩均通过，关闭副窗口后主窗口继续出画。副窗口 15 帧最大间隔 1093 ms，主窗口 125 帧最大间隔 900 ms，主动中断后重开 257 ms。主窗口 5 次请求均回收。滤镜 RTSP 370 个不同载荷，最大间隔 866 ms。现场 v0.9.31-dev 在 1335 秒时工作集 27.38 MiB、私有 59.31 MiB、堆 5.62 MiB、运行时 22.25 MiB、18 协程、258 句柄、18 线程、5 套接字、无 FFmpeg。

## v0.9.31-dev · 变量换绑、TTL 与图片透明度

TestWatchedVariablePixels 使用本机合成 320×180、10 fps H.264，单路 RTSP 读者跨越 --watch 重新绑定、认证 HTTP 写变量、2 秒到期。解码画面上部检测六位数字、单个数字与清空，下部逐帧检查运动，另查 RTP 时间戳单调、相机 PLAY 和编码启动计数、退出回收。单改绑定修复前启动两次，最大间隔 249 ms。修复后两轮 race 各 90 帧、89 次变化、一次 PLAY 和一次编码启动，最长 102.45 / 103.32 ms。已加入 Standard CI 解码组。

TestAnimatedOpacityRendersOnImagesTextAndClocks/image 在双线程图下 16 次中 8 次亮度断言失败，限定动态图片透明度图单线程后原断言连续 50 次通过。TestAnimatedGraphRejectsUnsupportedLayersAndOptimizesConstantTracks 检查静态图和动态混合图的线程选择。本机 TestDirectorBrowserAgainstLiveGateway 过滤后 RTSP 374 个访问单元、370 个不同载荷、最长间隔 944 ms，Chrome 预览重开 261 ms，恢复期最长间隔 1401 ms，7 次预览请求均关闭。

### Windows Standard 现场复核

v0.9.30-dev 在第 992 秒工作集 27.70 MiB、私有 58.93 MiB，堆 3.44 MiB，246 句柄。确认会话与 FFmpeg 均归零后备份并更新。v0.9.31-dev 包内和运行文件 SHA-256 均为 68cb22aad5609d03681a9a1dc67e50400dcc93a0b0404e4334eb07a08754f37d。开机任务启用且运行，监听全部 IPv4，匿名接口 401，输入持续增长，目标注册成功。

同时启动两个现场 Chrome 检查均超时。普通 MJPEG 预览只有一个槽位，未定位两次超时的具体阶段。分开复测 390 / 1366 px，首帧 1409 / 2191 ms，15 秒内绘制 61 / 123 帧、变化 60 / 122 次、最长间隔 360 / 275 ms，各一次请求均关闭，资源历史基线操作通过。运行第 228 秒观察到一个 GB 会话和一个 FFmpeg，工作集 27.39 MiB、私有 59.94 MiB、堆 4.86 MiB、运行时 18.23 MiB、24 协程、266 句柄、20 线程、7 套接字。第 237 秒输入从 5699 增至 5924 帧。尚未取得本版本平台接收端解码与长时趋势证据。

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

本地 go test -race -count=3 ./internal/webhook ./internal/app -run Webhook 通过。TestWebhookReplayAfterRestart 核对 503 等待期、签名与正文一致，TestWebhookSpoolDirtyRemovalAndReadyOrder 核对未到期项让行、删除失败后重试。另覆盖过期、容量、错误地址和密钥、永久拒绝、双实例互斥。

本页数据来自 Linux amd64 本机模拟，使用独立的 RTSP、SIP、RTP、HTTP/ONVIF 和数据源端点。解码和像素检查使用本机 FFmpeg。设备、平台转封装、播放器和网络分别影响最终画面。现场部署时按实际设备重新采集同一段的来源、发送和渲染记录。[现场排障](operations.md) · [协议矩阵](protocol-matrix.md)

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

### 现场观察

v0.9.16-dev 在原进程无会话、无 FFmpeg 时替换。Chrome 局域网 HTTP 预览 960×540，1366 px 首帧 1875 ms、54 帧中变化 53 次、最大间隔 1510 ms。当次读数包括送解码器最大间隔 887 ms、关键帧 1075 KiB、管道写 225 ms、网关间隔 595 ms、解码绘制 3 ms。各项可能重叠，仍需复测定位。390 px 首帧 1026 ms、71 帧中变化 70 次、最大间隔 472 ms。关闭后 FFmpeg 归零，网络端点从 7 回到 5，协程从 30 回到 18。输入从 124 增至 1449 帧。

升级前 v0.9.15-dev 同一进程运行 2544 秒，累计收到 63603 帧。最后一次采样 RSS 29.80 MiB、私有内存 61.48 MiB、Go 堆 7.25 MiB、运行时 25.99 MiB、线程 19、句柄 258、网络端点 5、协程 18、GC 2636 次、累计暂停 206.46 ms。873 至 1575 秒之间的 13 轮采样中句柄均为 258、端点均为 5，未观察到持续增长。随后四轮远程采样超时，1918 秒仅获得部分指标，2544 秒重新获得完整采样。观察窗口覆盖空闲拉流和预览退出，仍需在重复点播、滤镜切换和弱网负载下复验。

## v0.9.15-dev Windows 资源采样

工作区增加 Windows 线程与本进程 TCP/UDP 端点计数，按需共享五秒缓存。TestWindowsProcessResourceEndpoints 在 Windows 独立测试进程中打开回环 TCP 和 UDP，连同 TestResourceStatusProcessCounters、TestOwnerRows 三项通过。Linux 本机资源定向 race、Chrome 桌面、移动、只读回归通过。Standard 和 Standard race 各 25 包、Lite 与 Lite-Web race 各 20 包以及 vet 通过。18 包校验和、SBOM、凭据审计通过。Windows Standard 实装哈希匹配，旧版备份存在，开机任务启用且运行，监听全部 IPv4，匿名访问返回 401，输入 25 fps，GB 119 已注册。桌面和窄屏 Chrome 局域网预览连续变化，关闭后 FFmpeg 归零。平台端解码和长期资源趋势仍待验证。

事件录像回归 TestEventCapturesPreAndPostAndReleasesSubscriber 曾在全量 race 中耗时 1.07 秒、仅录得 5 帧。原测试以真实 Sleep 向 120 ms 事件窗口送帧，调度停顿会让测试跨过截止时间。使用 testing/synctest 固定时钟，验证 60 ms 再触发，在 140 ms 尚未关闭、180 ms 准时结束，读取磁盘文件校验全部 9 个视频 PES 与权限及订阅释放。定向 race 连续 100 次通过。磁盘阻塞下的真实丢帧需单独测量。

Windows Standard SHA256 为 8a121bb006ae5e9b385250a4d458ec1b787b003120c8b5540a27edd299b6ef65。Chrome 局域网 HTTP 预览 960×540，1366 px 首帧 1908 ms、100 帧中变化 99 次、最大间隔 213 ms，390 px 首帧 1318 ms、99 帧中变化 98 次、最大间隔 498 ms。启动初期与关闭预览后约运行 90 秒的两个采样点，RSS 20.98 → 26.83 MiB，私有内存 54.32 → 59.48 MiB，Go 堆 3.53 → 3.74 MiB，运行时 17.20 → 21.99 MiB，线程 16 → 19，句柄 207 → 245，网络端点 5 → 5，协程 18 → 18。

## v0.9.14-dev 场景与自动化

场景工作区支持手机点选多层、选择全部动画轨道、批量平移与对齐播放头。Chrome director-smoke 覆盖双轨调整、越界整批拒绝、锁定、撤销重做、手机多选和离开后读者归零。操作仅改变草稿的轨道开始时间。

### MQTT 客户端细粒度授权

该版本的 Standard 通过 `workflow_account` 绑定客户端和集成账号，执行前按同一图版本核对变量、场景和录像权限。当前源码还可按精确写权限订阅[固定变量主题](workflows.md#mqtt-变量直写)。详见 workflows.md。TestMQTTWorkflowBrokerToWebAndTTL 验证本机两种订阅模式、变量精度和过期，TestMQTTWorkflowAccountRechecksDestination 验证图改版后重新授权。定向 race 和 Chrome 1366/390 px 工作流、双客户端保存与重新载入通过。18 包 SHA256、SBOM、凭据审计通过，Windows Standard 已部署。现场 MQTT 业务授权和场景修改未实测。

本机 i7-10700K 的 BenchmarkMQTTWorkflowAdmission 为 27.81 ns/op、0 B/op、0 allocs/op，仅测滑动窗口准入。四套 Go 测试和 vet 已通过。

现场 v0.9.13-dev 运行 601 秒，网关 RSS 25.96 MiB、Go 堆 3.31 MiB、246 个句柄，运行 886 秒时为 26.64 MiB、4.13 MiB、246 个句柄。两次采样均无 FFmpeg。该版本两次已关闭的 TCP 点播各写出 235 帧，首帧耗时 548 与 722 ms，最长写帧间隔 157 与 177 ms，最长 TCP 写入 1 与 21 ms，恢复计数均为零。平台渲染待验。

2026-12-28 22:10 UTC Windows Standard v0.9.14-dev 已更新，备份存在，程序 SHA256 为 6d77528e6fb58b4e607212338c03b19bf5d801e87f4bca6e45dabdef688b324c。开机任务 Enabled/Running，全 IPv4 监听，匿名状态请求 401，已注册，输入 74→1424 帧。Chrome LAN HTTP 桌面 1366 px 实绘 122 帧、121 次变化，首帧 1132 ms，最长间隔 251 ms。390 px 实绘 121 帧、120 次变化，首帧 2067 ms，最长间隔 362 ms。预览期间观察到一路 TCP 点播，网关写出 237 帧，首帧 858 ms，最长间隔 160 ms，最大 TCP 写入 14 ms。两次预览均关闭，点播结束后 FFmpeg 从 2 回到 0，Go 协程从 29 回到 18。工作台暂缺 Windows 线程与套接字数，平台解码与长期趋势待验。

## v0.9.13-dev 关键帧反馈恢复

启用反馈后，网关在仍有订阅并持续收到视频包时按连接合并 PLI/FIR，每秒最多一次，每轮至多三次。FIR 重传沿用原序号，关键帧成功发布后停止重试。等待中的新订阅共用剩余次数，连续视频缺口只触发一轮输入恢复。复用视频回调，无新增常驻任务、定时器或帧缓存。本机 TestKeyframeFeedbackLossAndRecovery 使用 TCP fake RTSP 验证重试上限、重新触发和恢复停发，TestKeyframeRequestCoalescing 模拟 64 次订阅代次变化与连续丢包，TestKeyframe 系列 race 通过。每路源新增三个原子计数器（24 字节），工作台和 Prometheus 公开重试、提交失败及用满三次请求的轮数。相机响应与平台播放待验。

本机 Standard 和 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet 通过。TestKeyframeWriteFailureBudget 注入提交错误，TestMetricsExposeKeyframeFeedback 检查 Prometheus 计数。视觉组 28 项通过，零跳过。Chrome 场景、数字视角、变量、工作流、实时合成源集成通过。现场旧版 v0.9.12-dev 在运行 812 秒时有一次点播，网关 RSS 27.55 MiB、Go 堆 4.53 MiB、254 个句柄和一个独立 FFmpeg 进程。896 秒时已无点播和 FFmpeg，RSS 27.56 MiB、Go 堆 5.39 MiB、249 个句柄。此观察窗口不足以推断长期增长。

Chrome 编辑器桌面、移动、只读测试通过，手机历史操作区从三行收至两行。六平台共 18 包通过校验和、SBOM 与凭据审计。现场 v0.9.12-dev 更新前最近三次 TCP 点播分别写出 241、248、240 帧，首帧用时 674、522、591 ms，最长写帧间隔 188、203、179 ms，最大 TCP 写入 2、1、1 ms。三次均已关闭，接收端实际解码未知。

2026-12-28 21:51 UTC Windows Standard 已在空闲时替换，SHA256 为 9e16248c1127a1c7cd905b1fe87c22a6c5d445de3830056414e00352ba25367a。旧版备份存在，开机任务 Enabled/Running、IPv4 全网卡 18080、匿名状态请求 401，GB 119 注册，输入从 47 帧增长至 1047 帧。现场 LAN HTTP Chrome 1366 和 390 px 分别绘制 121 帧、120 次变化，画面 960×540，首帧 658 / 981 ms，最长绘制间隔 272 / 240 ms。两次预览连接均关闭，页面错误为零。42 秒时网关 RSS 25.16 MiB，Go 堆 3.44 MiB，249 个句柄，FFmpeg 已退出。此次验证为网关预览，平台播放器需独立观测。

## v0.9.12-dev 低帧率与资源监控

Standard 与 race 各 25 个包，Lite 和 Lite-Web race 各 20 个包、vet、Chrome 编辑器、场景、数字视角、变量与工作流回归通过。六平台三版本 18 个包的校验和、SBOM、凭据审计通过。Windows Standard 实装哈希与包内一致，旧版备份存在。启动任务已启用且运行，全 IPv4 监听，匿名请求 401，注册正常，输入从 49 增至 2924 帧。局域网 HTTP Chrome 390 px 预览 121 帧、120 次变化，首帧 1230 ms、最长间隔 247 ms，关闭后 FFmpeg 数量回到零。运行 25 秒与 117 秒时网关 RSS 20.79 / 25.52 MiB，句柄 208 / 246，需继续观察空闲回落。平台接收端播放仍待验证。

本机 Linux amd64 合成 H.264 / HEVC 声明 25 fps，按一秒 PTS 间隔跨 33 位时间边界送入一个关键帧与三个预测帧，收到当前帧再送下一帧。TestFilterSingleRandomAccessPicture 首帧 37.56 / 37.20 ms，后续均小于 1 ms。额外 AUD 的旧实验会导致预测帧时间偏离，已替换。BenchmarkPSReplayWrite/decoder 128 KiB 在 io.Discard 上 4001 ns/op，0 B/op、0 allocs/op。CI 视觉组本机复跑 28 项无跳过。TestDirectorBrowserAgainstLiveGateway 一轮 RTSP 187 个访问单元、180 个不同载荷，最长间隔 1.538 s，Chrome 预览 81 帧，退出后处理器归零。切场景仍会等关键帧。资源进程筛选、键盘焦点、桌面和窄屏、只读账号通过 editor-smoke。

## 2026-12-28 20:01 UTC 现场 GB 点播与后续工作区测试

Windows Standard v0.9.7-dev 两次实际 TCP 点播均由对端断开，输入和发送队列零溢出。下面是网关侧数据，平台解码、画面更新和浏览器缓冲待独立验证。

| 现场会话 | 持续 ms | ACK ms | 等 IDR ms | 启动编码进程 ms | 启动至编码输出 ms | 首帧写完 ms | 视频帧 / 音频包 | 最大写帧间隔 ms | 最大 TCP 写入 ms |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | 24357 | 40 | 96 | 9 | 364 | 510 | 244 / 590 | 161 | 2 |
| 2 | 26357 | 38 | 1975 | 8 | 521 | 2545 | 244 / 591 | 172 | 1 |

两次运行各启动一次编码进程。点播中分别采到 FFmpeg CPU 184.7% 和 188.1%（单核 100%），RSS 472.82 和 462.96 MiB，输入 25 fps、输出 10.3 和 10.2 fps。网关在第二次点播中采到 RSS 28.37 MiB、Go 堆 4.44 MiB、251 个句柄。采样值不代表长期峰值。

后续源码增加点播 video_timing。TestPlaybackVideoTiming 覆盖普通 PS 和超过 512 KiB 的非池化帧，结束保留与无时标最长间隔清理。定向 race 三轮通过。TestDecodedPlayback 本机 8 场 UDP/TCP 共 480 帧解码匹配、0 场停帧、最大到帧间隔 40.60 ms。Chromium 模拟状态验证桌面和手机的耗时明细与缺失时间戳。BenchmarkProgramMuxerAgeLimitedFanout 250 ms，双目标每轮 25 视频帧和 50 音频包，H.264+A 76931 ns/op、H.265+μ 59937 ns/op，均显示 0 allocs/op。

## 4K 首次启动保护（v0.9.7-dev）

本机 Linux amd64 合成 H.264 3840×2160 25 fps，56.55 Mbps，最大 AU 391 KiB，G.711 μ-law 8 kHz。输入 4 秒后观察 100 ms。500 ms 队龄限制，单逻辑核原尺寸输出叠加遮罩和锐化。旧实现出现 64800 ticks（720 ms）的相邻 PTS 跳跃。新版三轮分别收到 45、43、43 张独立图像，音频 193、191、191 包，最长到帧间隔 166 ms，最大处理延迟 302 ms，最大音画时间差 120 ms。每轮单次启动，输入零溢出，逐帧解码核对遮罩内部 32×32 亮度及全帧哈希。该压力路径主动降低帧率，单核基准不等于现场吞吐保证。

正常资源下同一 H.264 输入加遮罩缩放到 720p，99/100 帧、197/200 音频包，最长间隔 45 ms，最大音画时间差 40 ms。HEVC Main10 4K 25 fps 含 B 帧，转 720p 得到 97/100 帧，193/200 音频包，最长间隔 50 ms，最大音画时间差 40 ms。复测时将 taskset 中的 2 改成实际可用逻辑核编号。

~~~sh
STREAMBRIDGE_TEST_4K=1 go test -count=1 -v ./internal/filter -run '^Test(Main10Live|H264Live4K)$'
STREAMBRIDGE_TEST_4K=1 STREAMBRIDGE_TEST_4K_NATIVE=1 taskset -c 2 go test -count=3 -v ./internal/filter -run '^TestH264Live4K$'
~~~

### 19:53 UTC Windows Standard v0.9.7-dev

Standard 与 race 各通过 25 包、Lite 与 Lite-Web race 各通过 20 包，vet、26 项视觉组无跳过，18 份包经审计与哈希、SBOM 复核。现场空闲切换后运行文件 SHA-256 为 d181f6f1bf1e4622fcaeefb19ccf15ac7b7e731c908fbcf35f2312b895d5db60。任务 Enabled、Running，Boot trigger，全 IPv4 监听。匿名 401，认证后注册正常，运行 19 至 65 秒输入帧 474 → 1624，丢包 0，工作集 20.73 → 28.41 → 25.87 MiB，FFmpeg 数量 0 → 1 → 0。

Chrome 现场 HTTP 预览 960×540，桌面首帧 383 ms、122 帧、121 次变化、最大间隔 289 ms。窄屏首帧 1079 ms、121 帧、120 次变化、最大间隔 395 ms。两次请求关闭，无页面错误。此窗口无 GB 会话。此前 v0.9.6-dev 第二场 TCP 点播 24343 ms，首帧 748 ms，244 视频帧、588 音频包、最长写出间隔 159 ms。两版本均需另测接收端持续播放。

## v0.9.6-dev 工作区验证

Linux amd64 定向 race 通过 TestIntegrationSceneScopes 和 TestDirectorAPIAppliesConfiguredSceneAndCancel，后者用本机按需源检查服务账号直接访问导演被拒、通过获准工作流触发后运行状态改变。缓存命中的场景权限检查在 AllocsPerRun(100) 为零分配，仅覆盖 integrationRevision。Chrome 合成状态覆盖桌面、手机、只读视图、编码队列和 GC 增量的纯数值导出。

## 2026-12-28 19:40 UTC Windows Standard v0.9.6-dev

Standard、Standard race 各 25 包，Lite 与 Lite-Web race 各 20 包，vet 通过。18 份安装包通过内容审计、版本、SBOM 和 SHA-256 复核。现场运行文件 SHA-256 为 8733f4688cb160a9dfdb7e150f24ce6ecf06d14b372ec42e09032a35d546d43e，匹配包内 Windows Standard。开机任务启用且运行，全 IPv4 监听，匿名 401，认证后输入和注册正常。Chrome 局域网 HTTP 预览 960×540，1366 px 首帧 2223 ms、122 帧、121 次变化、最长间隔 250 ms；390 px 首帧 1087 ms、116 帧、115 次变化、最长间隔 740 ms。两个预览请求均已关闭。

一场现场 GB TCP 点播共 27207 ms，ACK 40 ms，首帧 2442 ms、第二帧 2515 ms、末帧 27197 ms。网关写出 244 视频帧与 573 音频包，最长视频间隔 1090 ms，最后音频领先 106 ms，对端关闭。发送队列峰值 2 帧，零溢出。编码输入队列峰值 25 帧，队龄超限一次，丢 25 帧含 12 视频帧，恢复一次，编码启动两次，最长间隔 1091 ms。该样本优先跟踪编码积压和恢复，尚无接收端渲染证据。运行 34 至 81 秒网关工作集 26.66 至 27.24 MiB，短窗包含预览和点播，持续增长待验证。

## 2026-12-28 19:25 UTC Windows Standard v0.9.5-dev

现场空闲时从 v0.9.2-dev 切换，旧版备份存在。包内和运行文件 SHA-256 均为 e182ac6ed9a4416bbf892484bbcafaaad4a071a3d7190a868187873a9a90a185。启动任务 Enabled、Running，有 Boot trigger。监听 0.0.0.0:18080，匿名状态请求 401，登录后看到 streaming 和 registered。运行 9 至 74 秒期间输入帧 224 → 1849，丢包计数为零。该窗口 GB 会话数为零，平台接收与播放仍待验证。

Chrome 通过局域网 HTTP 非安全上下文打开现场摄像机，兼容预览为 960×540。1366 px 首帧 1602 ms，122 帧、121 次画面变化，最长间隔 515 ms。390 px 首帧 1020 ms，121 帧、120 次变化，最长间隔 355 ms。两个请求全部关闭，无页面错误或横向溢出。FFmpeg 进程数 0 → 1 → 0。运行 9、36、55、74 秒时工作集依次 20.41、26.91、27.27、26.21 MiB，句柄 200、245、249、247。短测无法判断长期增长。

## 服务账号工作流回归（现场更新后源码）

TestIntegrationDebounceReconfiguration 验证 60 秒防抖事件在重配时被取消，新图增加未授权录像动作后整图拒绝。编译时提取每步目标，授权依照当前图版本逐次核对。100 次热路径检查平均零分配，仅覆盖 integrationRevision。TestIntegrationMappingUsesCanonicalFields 验证动态变量映射拒绝重复、大小写歧义字段。

## 2026-12-28 v0.9.5-dev

TestIntegrationAccountScopes 经真实 HTTP 处理函数和本机工作流验证授权变量写入、只写响应、禁止枚举、重复事件、工作流修改后重新检查目标、录像触发越权与未启用错误。TestSampleFilterFPSIsImmutable 检查历史帧率与最新采样分离，TestDiagnosticsAnonymizePlaybackAndHistoryWithoutChangingLiveIDs 检查虚拟通道嵌套别名。TestRepeatedPreviewCancellationReleasesFanoutResources 在 race 下重复三轮共 384 次，检查会话、队列和处理函数释放。

Standard 和 race 各 25 包，Lite 和 Lite-Web race 各 20 包通过。vet、桌面和手机 Chrome、工作流和真实网关配合模拟 RTSP 的浏览器回归通过。18 份归档的版本、SBOM、SHA-256 和审计通过。Windows Standard exe SHA-256 为 e182ac6ed9a4416bbf892484bbcafaaad4a071a3d7190a868187873a9a90a185，现场 SSH 超时，待更新。

## 2026-12-28 v0.9.4-dev 监看权限

TestScopedMonitoring、TestMonitorAccountValidation、TestPrivateWebAccounts 检查账号文件、越权请求、重复参数和遥测裁剪。editor-smoke.cjs 覆盖桌面与 320 px 登录。TestDirectorBrowserAgainstLiveGateway 在本机合成 H.264 摄像机上验证编辑员锁定后切换到 360 px 监看账号，检查预览、JPEG 遮罩和状态刷新。一次实测编辑视图绘制 83 帧，最长间隔 1105 ms，监看视图 48 帧，最长间隔 1004 ms。同步 RTSP 分支 190 个访问单元、181 种载荷，最长间隔 1005 ms。两次预览均结束，后端活跃请求归零，摄像机仅收到一次 PLAY。该测试包含场景重配和数字巡航，使用本机 Chrome 兼容预览。

Standard、Standard race 各 25 包，Lite race 和 Lite-Web race 各 20 包，vet、26 项视觉回归、Chrome 场景、数字视角、变量、工作流与 MQTT 均通过。TestMain10Live 本机 HEVC 4K Main10 25 fps 转 H.264 720p，输出 97/100 帧和 193/200 个 G.711 包，首帧 158 ms，最大帧间隔 51 ms，最大音画差 40 ms。18 份安装包通过审计和 SHA-256、版本、SBOM 校验。Windows Standard 可执行文件 SHA-256 为 9f5f3ab89793e9fc6a75cc0ef8af4048cd29b66b5cd153254bcd39ba776555d1。

更新前现场 v0.9.2-dev 采样，进程运行 3549、3660、3804 秒时，工作集分别为 28.11、29.31、28.21 MiB，堆为 5.82、5.80、4.56 MiB，句柄 261、261、256。前两次 1 个会话、1 个 FFmpeg，最后均为零。三次均为 25 fps、已注册。19:02 UTC 再次访问超时。该窗口仅覆盖一次会话结束。

## 2026-12-28 v0.9.3-dev 处理分支回归

TestProcessingStartupStages 检查零耗时与未完成阶段的区分、停止后保留最近一次结果和恢复时清空当前阶段。TestAdaptiveReopenAfterVideoExpiry 用真实 FFmpeg 和本机动态 H.264 图像，注入过期视频后从 IDR 恢复，再停止并重开同一分支。race 连跑八次通过，重新点播时直接启用自适应选帧，进程及上游订阅在退出后释放。

STREAMBRIDGE_TEST_4K=1 下 TestMain10Live 以本机 3840×2160 HEVC Main10 25 fps、14.01 Mbps 输入，含 B 帧，转 H.264 720p。一次运行等待关键帧 0 ms、进程启动 0 ms（毫秒取整）、编码输出 153 ms，队列峰值 2 帧，视频丢弃 0。4 秒输入及 100 ms 尾部观察窗口收到 97/100 张不同图像、193/200 个 G.711 包，首帧约 154 ms、最大间隔 49.2 ms、最大延迟 214.5 ms、最大音画时间差 40 ms。此合成用例与现场 H.264 4K 滤镜链不同。

一次与其他负载并行的 race 回归中 TestStandbyDuringOutage 等待占位画面超时，单项复测五轮通过。收紧占位图 FFmpeg 的输入和滤镜线程数，细分超时、管道、进程退出及 SPS/PPS/IDR 错误，仅显示白名单诊断。原超时和遮罩检查保留。两项占位测试 race 连跑四轮通过。超时的确切诱因尚未复现。最终 Standard、Standard race 各 25 包，Lite、Lite-Web race 各 20 包，vet 均通过。视觉组 26 项无跳过。Chrome 桌面和窄屏工作台、只读账号、导演、数字视角、变量、工作流及本机合成 RTSP 直播回归通过。

## 2026-12-28 v0.9.2-dev 本机回归

- TestPreviewFrameSelection 以 1280×720 动态测试图分别生成 1、5、8、25、60 fps 两秒输入。FFmpeg 输出 960×540，分别有 2、10、16、16、16 帧，相邻解码帧校验值不同。该项测试滤镜选帧，实际摄像机与浏览器另测。
- editor-smoke 覆盖非安全 HTTP 下逐字节拆分头部、分段 JPEG、下一段未发时首帧可见、停顿提示、下一帧颜色恢复、异常长度及流回收。Chrome 桌面、手机、只读回归通过。资源页用合成数据检查网关与编码进程分列、导出纯数值采样和 320px 窄屏。
- TestRetryPreservesSignedEventAndCounters、TestWebhookRetryPolicy 及原有 fake HTTP 回归覆盖 503 后成功、事件 ID 与签名稳定、超长等待拒绝、队满、跳转和失败计数。
- 本机真实网关与 Chrome、FFmpeg、合成 RTSP 三轮通过后，附加全套回归一次未及时显示巡航细节。预置位 5 秒后切换，原页面每 3 秒读取一次，状态可能超过 7 秒断言窗口。调整到期刷新，保留原超时和真实像素断言。

修复后 TestDirectorBrowserAgainstLiveGateway 连跑 6 轮通过。Chrome 实际绘制 80、81、81、86、84、89 帧，最大绘制间隔分别为 1504、1005、1505、901、1006、805 ms。各轮退出后预览处理器均归零。Standard 与 race 各 25 包、Lite 与 Lite-Web race 各 20 包、vet 通过。本机滤镜视觉组 26 项通过，无跳过。

### Windows Standard v0.9.2-dev 现场更新与浏览器回归

六平台三版型共 18 份归档通过 SHA-256、版本、SBOM 和凭据审计。Windows 运行文件与包内程序的 SHA-256 同为 9d85581eb4cbbe8d51325b7d696d04847cec520d178f943a50bb8be5c1f4a69b。保留上一版回滚副本。开机任务有启动触发器，已启用且运行，Web 监听 0.0.0.0:18080，匿名状态返回 401，认证后来源 streaming、目标 119 registered。输入 25 fps，视频帧计数 649 → 1049 → 2974 → 10325。局域网返回的 preview.js、operations.js、director.js、app.js、style.css 与工作区内容一致。

通过局域网 HTTP 访问已部署的工作台，真实 Chrome 使用非安全上下文兼容路径，解码尺寸 960×540。每次首帧后再观察 15 秒，绘制时缩小至 96×54 比较相邻像素，未保存现场画面。首帧时间从点击前起计，最长间隔仅统计相邻绘制。

| 浏览器视口宽度 | 首帧 | 绘制帧数 | 相邻有变化 | 最长间隔 | 末帧距停止采样 | 页面横向溢出 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1366 px | 621 ms | 106 | 105 | 280 ms | 28 ms | 0 px |
| 390 px | 1174 ms | 110 | 109 | 338 ms | 89 ms | 0 px |

两次请求均正常回收，页面错误 0。预览期间 FFmpeg 子进程 1 个，停止后回到 0。停止后网关 WorkingSet 27.31 MiB，堆 5.66 MiB，260 个句柄。窄屏用同一桌面 Chrome 调整视口。此处验证的是现场工作台原画预览，GB 平台转封装、接收端解码和音画同步仍待验证。

本机追加 TestRetryExhaustionAndShutdown 检查重试用尽及取消，webhook 包 race 连跑三轮。editor-smoke 新增 Webhook 重试次数的 Web 编辑、YAML 保存和刷新回读。

### Windows v0.9.2-dev 资源窗口

17:48 至 18:18 UTC 共 31 个计划采样点，20 次有效，11 次失败。末次有效数据在 18:09:48，随后 SSH 与 Web 连接超时。有效样本中 PID 一致，目标 20/20 registered，输入增加 31901 帧，无源丢包或重连，WorkingSet 25.32–28.64 MiB、PrivateBytes 57.80–60.82 MiB、活堆 3.45–7.14 MiB、runtime 21.73–26.24 MiB，句柄 228–260、线程 16–20、协程 18、套接字 5。末次有效工作集 27.48 MiB、活堆 3.77 MiB。分钟采样错过了短时预览子进程，无法推断其峰值，也没有完整覆盖 30 分钟。

来源过载累计 1 → 5。中途单独读取时，输入为 3840×2160 H.264、8 bit、25 fps、约 15.89 Mbps、GOP 50 帧。PS 队列无溢出，AU 输入队列与滤镜状态均出现 3 次队龄超限、38 张视频丢弃，滤镜累计启动 6 次。与网关源 RTSP 丢包分开计数。尚未取得各次平台解码数据。

### Windows v0.9.1-dev 更新前现场采样

17:05:56–17:35:55 UTC，按分钟采样 31 次，其中一次 SSH 重连后取得数据，进程 PID 相同。输入帧增加 44978，注册 31/31，来源丢包和重连计数均为零。网关 WorkingSet 27.05–30.08 MiB、PrivateBytes 58.94–61.89 MiB、活堆 3.50–6.61 MiB、runtime 25.75 MiB 左右。句柄 254–267、线程 18–19、协程 18–24、套接字 5–7。FFmpeg 子进程 0–1 个，工作集最高 471.81 MiB、私有内存最高 1107.70 MiB，空闲样本多次回到 0 个子进程。该窗口内未见持续单调增长。来源溢出计数 4 → 10，处理分支观测到自适应选帧，需继续核查每次启动开销和接收端停顿。分钟采样不能捕捉全部峰值。

## 2026-12-28 16:47 UTC Windows Standard v0.9.1-dev

Standard 与 race 各 25 包，Lite、Lite-Web race 各 20 包，vet、JS 语法、diff 检查通过。重新生成的六平台三版型共 18 个归档，逐份校验 SHA-256、SBOM 版本、二进制版本标记与凭据扫描。Windows Standard 运行文件和 ZIP 内 exe 的 SHA-256 均为 9f3b2dc89aab04c61d83bf18a91522cc6b1ac052778b17c5c40898b42c192d6b。

现场更新保留旧版回滚副本。首次远程长命令执行失败，随后脚本文件受现场执行策略限制，两次均确认原版仍运行。通过较短的任务管理命令完成替换。计划任务 Enabled、Running、有开机触发器，监听 0.0.0.0:18080，HTTP 首页 200，匿名状态 401，受限登录文件认证成功。输入帧 24 → 699 → 1849，25 fps，目标 registered。后两次工作集 21.38、21.64 MiB，句柄 213、217，活动会话为零。局域网返回新版图层定位代码。仍待长测及接收端核验。

本机 Linux TestRepeatedPlayback 在四分钟内完成 4800 次 fake SIP 点播，事务到期前后活堆 5113 → 1133 KiB，RSS 26824 → 26360 KiB，goroutine 6 → 6，文件描述符 10 → 10。冷启动 RSS 13704 KiB，测试结束时运行时保留内存仍高于冷启动。

## 2026-12-28 v0.9.1-dev 预览与直播争用

- TestPreviewWithFilterYieldsToLiveRendition 在单名额下跑 10 轮 race，真实 Gateway 的临时订阅退出、正式编码接管、忙时拒绝新草稿、结束后草稿恢复及名额归零通过。该测试在等待输入关键帧阶段验证交接。
- Chrome editor-smoke 覆盖桌面、手机、只读，逐一添加 16 类图层，验证可视范围、键盘选择和属性下拉定位。director、digital-view、variables、workflow 浏览器脚本通过。CI 视觉组 26 项通过，无跳过。
- 本地巡航脚本此前把浏览器 window.name 当预期场景名。修复后精确检查当前主场景，并通过实际 canvas 绘制序号区分两次读取同一帧。TestDirectorBrowserAgainstLiveGateway 三轮从本机合成 H.264 RTSP 输入至 FFmpeg、工作台 MJPEG 与 RTSP 读端，Chrome 绘制 107、107、105 帧，最长间隔 1005、1100、1005 ms。RTSP 分别观察到 155、153、152 个不同载荷，最大间隔 1.005 s。各轮只拉一次，热改图层、临时场景恢复、控制页关闭后巡航均保留预览，离开页后服务端预览处理数为零。测试含关键帧等待，不能代表真实 GB 浏览器端。
- Linux amd64 i7-10700K 单核运行 BenchmarkPreviewMJPEG，单次转发 32 个 64 KiB 合成 multipart 载荷，三轮分配中位数 1096738 → 79626 B/op，1003 → 910 allocs/op，耗时中位数 910813 → 703905 ns/op。仅计算转发，不含编解码、网络和浏览器。每个活跃解码流独占 32 KiB 复制缓冲，普通一路、成对对比最多两路，结束后释放。长度偏大和偏小均拒绝，MJPEG 和重复取消相关 5 项 race 各跑 5 轮通过。

## 2026-12-28 14:08 UTC 当前工作区媒体与并发回归

Go 1.27.5 在当前工作区执行滤镜视觉回归组 26 项，26 项通过且无跳过。组内包含 TestAdaptiveSelectRecovers，使用本机 FFmpeg 对合成 H.264/H.265 和含 B 帧媒体进行实际编码解码，校验时间戳连续、恢复帧间隔、输出内容和隐私遮罩。Standard 全量 go test 与 race 分别通过 25 个包。Lite 与 Lite-Web race 分别通过 20 个包。go vet、全部嵌入 Web JavaScript node --check 和 git diff --check 通过。MQTT 重绑与自适应滤镜定向 race 2 项通过。

本轮新增 filter-processing.md。滤镜编码进程在真实状态查询时按需采 CPU/RSS 并缓存一秒，空闲时无后台资源采样。正常访问单元写入复用一个超时定时器。文档清楚区分处理分支的自适应选帧与摄像机 RTP 丢包计数。

受限 SSH 只读采样于 14:01 UTC 确认现场仍运行 Windows Standard v0.8.9-dev，计划任务 Enabled/Running 并含 Boot trigger，Web 监听 0.0.0.0:18080，目标 119 registered。摄像机帧数在两次读数之间增加 26,000 余帧（间隔记录与帧率不符，不用于速率估算），采样帧率 25–26 fps，无 RTP 丢包、无重连、无 FFmpeg 子进程，活动 GB 会话为 0。工作集约 71.85 MiB，PrivateBytes 64.52 MiB，Go live heap 8.96 MiB，runtime sys 29.996 MiB，handles 280，threads 20，sockets 5，goroutines 18。与两分钟前样本相比，工作集、PrivateBytes 和 handles 近似不变，live heap 波动约 0.12 MiB。旧版现场累计队列溢出计数增加 5。该指标未提供新版本 ps_queue/au_queue/处理分支细分，当前采样不足以定位增量归属。本轮部署前后将继续核对相同计数。

以上现场数字仅描述该 Windows 旧版本的两个短时只读快照。它们不证明工作集长期无增长，也不证明用户平台浏览器持续播放。最新工作区仍需完成包重建与校验、前端 live smoke、本次现场部署、部署后采样，以及 Git 提交和一次推送尝试。

## 2026-12-28 Windows Standard v0.9.0-dev

在当前工作区通过 Go 1.27.5 重建 Standard、Lite-Web、Lite 共 18 个归档，范围为 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64。每个 SHA256SUMS 项均通过校验；包审计对 18 个归档的路径、文件清单和 SBOM 引用检查全部通过。Windows Standard 包含架构说明、中文部署文档、示例配置、许可、第三方通知和本轮 filter-processing.md。Package audit 的 7 项测试通过。Windows exe 的候选 SHA-256 为 `ae561d65584b64853cd98742010f6913321987f7bf53dee775b3d13a1f12488b`。当前包目录是 dist/v0.9.0-dev，Windows Standard 位于 streambridge-windows-amd64.zip。

授权的 SSH 部署只替换 D 盘 StreamBridge 目录中的程序文件，保留原配置、登录文件、素材与任务设置，并留下旧版回滚副本。部署后远端版本为 v0.9.0-dev，实机 exe SHA-256 与候选一致。计划任务 Enabled/Running 且有 Boot trigger；IPv4 Web 监听 0.0.0.0:18080。根页面 HTTP 200，匿名 /api/status 为 401。认证状态查询正常，camera H.264 源持续 streaming，25 fps 左右，target-119 为 registered。上传时的 zip 和临时部署脚本已从远端移除。

部署初期两次 guarded update 尝试由保留旧二进制机制回滚。一次回滚的任务停止等待存在竞态，现场旧服务曾短暂停止。随后在确认原 exe 哈希、状态 API 和监听后手动恢复原版计划任务运行，并加上停机状态轮询、自动回滚状态等待后完成 v0.9.0-dev 部署。失败尝试没有更改配置或登录文件。

当前源码集成的真实摄像机滤镜分支曾启动 FFmpeg，输出 247 帧后进入 idle 并释放 PID；该时段输入队列记录一次溢出、丢弃 12 个视频副本，最长输出间隔 990 ms。FFmpeg 峰值工作集约 259.75 MiB。此处是处理器进程和网关分开统计。当前点播会话 0，无法据此证明 GB 终端持续解码或测得平台端实际画面卡顿。后续采样明细见下。

### Windows v0.9.0-dev 采样结果

计划每分钟一次，共 31 次。前 25 点同一 PID，跨度 1443 秒，后 6 点远端读取失败。来源帧 7347 → 43424，约 25 fps，丢包与重连均为零。25 点目标均为 registered。WorkingSet 24.66–28.00 MiB，PrivateBytes 57.73–59.91 MiB，堆 3.41–7.83 MiB，runtime sys 首末 21.74 → 22.00 MiB，GC 411 → 2107，句柄 230 → 270（峰值 278），线程 18 → 20，协程首末均 18，socket 首末均 5。采样点间处理分支累计输入 605 → 3654、输出 247 → 1482，队列溢出 1 → 6，丢弃视频副本 12 → 72，最长间隔累计峰值 1408 ms。分钟级采样未捕捉到活动 FFmpeg PID，无法用于估算子进程峰值。缺测后 SSH 与工作台一度连接超时，随后匿名状态接口再次返回 401。仍需连续采样和接收端画面核对。

## 点播连续性

| 检查项 | 样本和结果 |
| --- | --- |
| GOP 中途加入 | H.264 Main 1280×960，25 fps，GOP 50，G.711 A-law。每轮 5 通主动 TCP、3 通 UDP，选取 8 个 GOP 偏移，ACK 延迟约 40–1,000 ms，连续两轮。16 通全部从带 PSM、SPS、PPS 的随机访问帧开始。 |
| 首帧与后续画面 | 从发出 ACK 到收全首个 IDR 约 40–1,881 ms。每通 60 帧，960 帧全部按顺序匹配参考画面，相邻帧都有变化，首帧后停帧 0/16。两轮最长收帧间隔分别为 42.38 和 40.80 ms。2026-12-27 重新跑最终源码 `STREAMBRIDGE_TEST_PLAYBACK=1 go test -p 1 -count=1 -v -run '^TestDecodedPlayback$' ./internal/gb28181`，H.264 Main 1280×960/25 fps/GOP50 + G.711 A-law 真实 paced loopback 共 8 次随机 GOP 点播，480 帧全部按参考顺序解码且连续内容变化，最长 ACK→IDR 1.881 秒，最大 interarrival 40.593 ms，最大冻结数 0/8。覆盖跨 RTP 时间戳回绕、快速 BYE/重开和 2xx 重发。 |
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
NODE_PATH=./bin/ui/node_modules node scripts/asset-library-smoke.cjs ./bin/streambridge
```

现场看到 HTTP 403 时，记录设备、请求时刻和响应状态，在工作台同时查看有无新 INVITE。收到 ACK 后应能看到 TCP 连接、首帧、第二帧和持续增长的写出计数。对同一时段的平台输出还需比较解码顺序、相邻帧内容、播放器丢帧和缓冲。静止场景检测只能提示相似画面，无法单凭相似像素断言停帧。

## 2026-12-25 本机回归与旧现场状态（历史记录）

2026-12-25，Go 1.27.5 在 Linux amd64 本机对本轮源码完成串行与竞态回归。Standard 串行 776 项、Standard race 776 项、Lite race 546 项、Lite-Web race 548 项通过。`go vet -p 1 ./...`、全部嵌入式 JavaScript 语法检查和 `git diff --check` 通过。历史 ring buffer 的范围/偏移、受控滤镜预览、历史浏览器预览、工作流载荷检查、工作台自动化页面、MJPEG test-source 和 loopback RTSP test-source 加入本轮验证。

TestDirectorBrowserAgainstLiveGateway 在 Chrome、FFmpeg 和 loopback fake H.264 RTSP camera 上连接真实 Go Gateway、Web API、滤镜 RTSP 输出与 MJPEG 预览。race 运行中持续读取 94 个内容不同的 decoded access units，最大观测间隔 804ms。测试覆盖活动播放中的场景图层保存热更新、实际遮罩/场景像素、trigger、renew、cancel、TTL 自动恢复、只产生一个 preview GET、导航后浏览器 request 终止及后端预览处理器归零。非 race 运行读到 130 个不同 access units，最大观测间隔 604ms。该浏览器测试使用合成图像和本机 fake camera。

`director-smoke.cjs` 使用真实嵌入页面、状态化本机 fake API 与变化中的 MJPEG 帧检查运行模式、重试 ID、图层操作、目标分配、日期例外、响应式、向导/专家切换、受控视频 probe/选择/草稿保存和临时预览回收。观察到八个 trigger、五次 cancel、三次 renew、16 种图层入口、三次保存应用、单一 MJPEG preview GET、导航后 reader 归零、390px viewport/doc 宽度一致和零 page errors。编辑过程计数 edit_preview_triggers 为 0。`digital-view-smoke.cjs` 覆盖数字预置、页面内巡航、停止后不再调度、导航复用取消、锁定取消和离页 timer 释放。`editor-smoke.cjs` 用新 Standard 二进制通过桌面/移动流程，含 video layer 配置与说明、保存/导出/重载，扩展视频 PTS、配置历史、变量、品牌及全屏图片图层配置。
2026-12-25 `editor-smoke.cjs` 增加 LAN HTTP 预览遇到配置重新载入的回归：在首个 MJPEG 请求尚未返回帧时执行磁盘配置 reload，再确认相同预览控制器没有 abort、同一个 canvas 继续显示，且预览请求没有被重开。fake MJPEG 变化帧、认证头、停止和重开均检查通过。工作台配置 API 来自本地进程，状态和媒体帧由 fake browser route 提供，此项不证明现场摄像机预览。桌面与 390px 手机视口均通过，截图以 desktop/mobile 后缀分别保存。

`TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask` 使用本机 FFmpeg 生成运动 H.264 MP4，经过安全素材暂存、滤镜编码及输出解码后确认视频替换摄像机画面、时间戳递增、片段结束恢复摄像机帧及后置隐私 mask。`TestVideoSceneGraphMapsMixedMediaInputsInLayerOrder` 核对 image/video/image 三个 FFmpeg 输入索引与参数顺序。该 test 不证明活动 Director 对话中的真实接收端播放或长期子进程资源成本。`go test -race -count=5 ./internal/source` 通过，fake RTSP fixture 覆盖运行中 primary 关闭、backup IDR/Discontinuity 恢复、不同 NAL marker、using_backup、PS/状态 PTS 连续和备用后续预测帧。自动回切策略、异分辨率遮罩坐标与现场设备仍未测试。

本轮 `TestRepeatedPlayback` 30 分钟 fake SIP/GB 点播 soak 通过，工具只保留了通过摘要。另用原测试进行 1 分钟可见采样并等待 SIP 事务 timer settle。起始 live heap 625 KiB、runtime sys 13,334 KiB、RSS 12,320 KiB、handles 10、goroutines 6；1200 次调用、约 60 秒时 live heap 4,913 KiB、runtime sys 28,698 KiB、RSS 23,864 KiB、handles 10、goroutines 6；timer 结束后 live heap 901 KiB、runtime sys 28,698 KiB、RSS 20,932 KiB、handles 9、goroutines 2，文件描述符 10 → 10。高频阶段 heap/对象数和 RSS 增长随 SIP timer settle/GC 回落，runtime sys 保留约 28 MiB。Linux 本次没有 PrivateBytes 采样。它不替代 Windows WorkingSet/PrivateBytes 和现场 30–60 分钟组合操作趋势。

历史缓存专项通过 `TestHistoryRingBoundsAndPayloadOwnership`、`TestHistoryRingDropsOversizedAndAgedEntries` 和 app SourceHistory 测试。缓存复制 NALU/payload 所有权，按年龄/字节/帧数淘汰，并从窗口内下一个视频随机访问单元开始。`/api/source-history` 只返回 codec、PTS/DTS、关键帧、接收时间与字节元数据，不回显视频负载。受控 history 默认关闭，重启清空。

Workflow 相关历史回归覆盖节点/载荷/历史容量、事件去重窗口、trailing debounce、cooldown、重试上限、每次 context 超时与并发上限。当前版本已增加版本化 DAG、白名单表达式脚本、周期/日历/告警触发、单步调试和隔离回放，最新浏览器证据见 2026-12-26 验收记录及工作流文档。

预览资源专项用真实本地 HTTP handler 和 H.264 PS fanout 进行 128 次连接、读取随机访问帧、取消的循环。每轮结束都检查 handler 与订阅计数归零、队列为空。测试 `go test -race -count=10 -run '^TestRepeatedPreviewCancellationReleasesFanoutResources$' ./internal/editor` 通过，覆盖 1,280 次取消；进程退出后 goroutine 数最多允许与基线相差 3。另有 GB 播放 4,800 次资源回收 soak。真实摄像机/平台和 Windows 现场当前状态不由该本地测试推断。

### 历史 Windows v0.6.0-dev 现场记录

此前部署时，自启动任务 StreamBridge 报 Running 且有 Boot trigger，监听为 0.0.0.0:18080。旧版本观测到输入为 H.264 1280×960 并持续增长帧数。一次采样 RSS 为 20.4 MiB、Go live heap 为 2.06 MiB、runtime sys 为 17.0 MiB、206 handles。该历史单点不能表示当前工作区或当前服务状态，也不是长期资源基线。

本轮 v0.7.0-dev 更新曾在 Windows 的 PowerShell 检查失败，之后保留旧二进制并完成路径核对。本轮 v0.7.3-dev Standard 已通过受控 SSH 上传和 SHA-256 校验后替换到 D:/bird/StreamBridge/streambridge.exe，旧程序保留为 streambridge.before-v073-*.exe 和 streambridge.before-v073-workflow-*.exe。计划任务 StreamBridge 为 Running，程序版本为 v0.7.3-dev，Web 绑定 0.0.0.0:18080，页面返回 200，未认证 /api/status 返回 401，认证 API 返回 200，工作台 workflow.js 与 /api/workflow 返回 200，认证 /api/health 返回 200，未认证 /api/health 返回 401。现场来源 camera-119 为 streaming，帧数持续增加，target-119 为 registered，健康评分为 100。该证据不等同于平台下发 INVITE、播放器连续解码或真实摄像机 PTZ 互操作。

本轮源码已重建 v0.7.7-dev 归档到 `/tmp/streambridge-packages-final8`，包含 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64 各自的 Standard/Lite-Web/Lite 共 18 个无 CGO 包。`sha256sum -c SHA256SUMS`、tar/zip 完整性检查和归档文本凭据扫描全部通过。Windows Standard 包内含安装说明、示例配置、最新场景/日期/数字视角/工作流/验收文档、LICENSE 和第三方通知。现场仍是先前已核验的 v0.7.3-dev，v0.7.7-dev 未部署，因目标主机当前不可达。Lite/Lite-Web 为本机包验证，Actions 本轮尚未在线执行。

工作区源码与文档已提交到本地 `main`。一次 `git push origin main` 超过 15 秒网络等待后超时，本轮不重复重试。远端当前没有收到这些本地提交。

现场 GB target-119 在 v0.7.3-dev 部署后状态为 registered，当前无活动点播会话。尚未向真实平台主动触发播放或将浏览器解码结果归因于网关。Ubuntu 没有部署。
本机 loopback RTSP test-source 使用 FFmpeg TCP reader 运行 2 秒，解码得到 26 帧。该结果只证明合成 fixture、gortsplib RTP 发布和本机 TCP 读取链路，不代表真实摄像机、GB 平台或浏览器互操作。

Standard CI 的 scripts/workflow-smoke.cjs 使用本地网关与 Chromium 覆盖桌面和手机视口下工作流画布操作、模拟、保存、运行、暂停与版本恢复。它与 scripts/editor-smoke.cjs 分开维护。


## 2026-12-26 当前工作区与 Windows v0.8.1-dev

当前 Go 1.27.5 / Linux amd64 回归为 Standard 866 tests、Standard race 866、Lite race 610、Lite-Web race 612，均在 28 个包内通过。go vet -p 1 ./...、全部内嵌 JavaScript 语法检查、git diff --check 通过。tools/telemetry 的 fake 集成与单元测试通过 15 项。最新 Standard 二进制为 v0.8.1-dev。

最新前端 smoke 运行于 v0.8.1-dev 工作区二进制。editor-smoke 桌面和手机通过；director-smoke 8 次触发、5 次取消、3 次续期、16 种图层入口、单一预览请求、零浏览器异常；digital-view-smoke、variables-smoke 和 workflow-smoke 通过。Playwright 视口覆盖 1366×900、1440×1100 与 390×844，移动端文档宽度与视口相等。测试使用本机 fake API/视频帧与本机 Gateway，不代表现场平台播放。

Linux amd64、arm64、ARMv7、Windows amd64、macOS amd64、arm64 的 Standard/Lite-Web/Lite 18 个无 CGO 归档重建为 v0.8.1-dev，输出在 /tmp/streambridge-packages-v081。SHA256SUMS 18 项校验通过，ZIP/TAR 解包检查通过，归档文本和二进制的 RTSP 凭据、GitHub token、非占位密码模式扫描通过。已运行 Linux amd64 三个 edition 的版本子命令，均报告 v0.8.1-dev。GitHub Actions 在线运行和推送状态仍待验证。

Windows D:/bird/StreamBridge/streambridge.exe 已原子替换为 v0.8.1-dev，旧版留在同目录的 streambridge.before-v081-20261226.exe。StreamBridge 计划任务保持 Enabled 且 Running。主页面、login-brand.json、workflow.js 通过局域网 HTTP 返回 200，未认证 /api/status 和 /api/health 返回 401，使用受限固定登录文件完成认证请求并读取状态成功。Web 绑定 0.0.0.0:18080，访问地址为 http://10.126.126.11:18080/。现场 YAML、GB 注册身份、摄像机凭据、工作台登录文件均未修改。

现场 v0.8.1-dev 运行时使用 camera-119，输入报告 H.264、3840×2160、25 fps，最近采样约 14.5 Mbit/s，最大输入间隔 173 ms，累计丢包 0。target platform-119 为 registered、健康分 100。授权窗口内观察到 4 个真实平台 INVITE 事务均返回 SIP 200、ACK 确认后关闭，每次 sender 侧写出 188–205 个视频访问单元、ACK 至首帧 522–2456 ms、首帧后最大写出间隔 2064–2108 ms，TCP 慢写为 0，接收端解码状态 unknown。该证据证明信令事务和 sender 写出，不证明外部浏览器连续解码。target 目前无活动会话。

使用真实 Chrome 138 通过 Windows LAN HTTP 工作台登录并打开 camera-119 预览。15 秒观察到 9 至 128 帧、68 次采样像素变化，最大浏览器显示间隔 457 ms，预览 GET 1 次并在停止后结束。输入帧数同期增长 450。停止后 source/target sessions 均为 0，FFmpeg 子进程数为 0，无浏览器异常，桌面文档宽度 1366 px，390 px 视口没有横向溢出。预览活动时唯一 FFmpeg 子进程 RSS 约 69–70 MiB、PrivateBytes 约 75 MiB，约 8 秒采样窗口累计 CPU 7.1 秒。停止后网关 Go heap 约 6.1 MiB、runtime sys 29.8 MiB、RSS 28.4 MiB、PrivateBytes 60.3 MiB、handles 257。此为短窗口样本，不替代正在进行的现场 30 分钟趋势采样，也不代表完整外部播放器播放。

Linux Ubuntu 仍未部署。没有向真实 ONVIF 摄像机发送 PTZ 命令。平台接收端的解封装、浏览器解码、画面内容与音画同步仍需外部播放器证据。


## 2026-12-26 收尾回归、4K 诊断和 Windows v0.8.2-dev

本轮最新工作区 Go 1.27.5 / Linux amd64 完整回归为 Standard 867 项、Standard race 867 项、Lite race 611 项、Lite-Web race 613 项，均通过 28 个包。go vet -p 1 ./...、全部嵌入 JavaScript 语法检查和 git diff --check 通过。opt-in TestDirectorBrowserAgainstLiveGateway 使用 loopback fake H.264 camera、真实 Gateway/Chrome、FFmpeg 和 RTSP reader，通过活动播放中场景热更新、视频像素/遮罩、触发/取消/续期和请求回收。fake telemetry 集成 15 项通过。

最终 v0.8.2-dev 包含 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64 的 Standard/Lite-Web/Lite 共 18 个无 CGO 归档。SHA256SUMS 18 项、ZIP/TAR 完整性和归档凭据扫描通过，三个 Linux amd64 edition 的版本子命令均为 v0.8.2-dev。Windows Standard 包在远程核对 SHA-256 后部署，旧版保留为 streambridge.before-v082-20261226.exe。StreamBridge 计划任务 Enabled/Running，二进制 v0.8.2-dev，仍监听 0.0.0.0:18080。HTTP http://10.126.126.11:18080/、登录品牌资源和工作流脚本返回 200；未认证状态/health API 返回 401，认证请求返回 200。登录文件没有被修改或回显。

Windows v0.8.1-dev 的空闲现场 soak 已收集 31 点，首末 uptime 相差 1,817 秒约 30.3 分钟，采样错误 0。Source 仍为 streaming，H.264 4K 帧数 42,351 → 87,779，约 25 fps；source/target sessions 始终 0，health 100。WorkingSet 28.44–29.61 MiB，PrivateBytes 60.33–61.63 MiB，Go heap 3.92–7.61 MiB，runtime sys 29.80–30.05 MiB，handles 257–269，goroutines 19。该窗口没有用户预览操作或 INVITE，因此只能描述空闲时序。

v0.8.1-dev 实际平台 sender 状态中观察到 4 个 SIP 200/ACK 确认并正常关闭的 platform-119 会话，每次写出 188–205 帧。ACK 至首帧 522–2456 ms，首帧后最大 sender 写出间隔约 2,064–2,108 ms，TCP 慢写为 0，队列峰值 1–2 帧，音频包与视频帧均持续计数。Playback 状态为 external_decode=unknown，所以这不是外部终端解码证据。

Chrome 138 通过 HTTP LAN 地址登录 v0.8.2-dev，真实输入为 H.264 3840×2160。兼容预览 15 秒读到 130 帧，变化采样 7 次，最大浏览器显示间隔 458 ms。单个 preview request 正常结束，停止后 source sessions 回到 0、FFmpeg child count 为 0，页面无 JavaScript 异常，390 px 窄屏不横向溢出。预览阶段 Go heap 约 2.54–5.82 MiB、runtime sys 17.2–21.5 MiB、RSS 21.9–25.0 MiB、PrivateBytes 54.6–57.8 MiB、handles 232–256、goroutines 20–25。相比 30 分钟 idle baseline，这次过程短，不能单独下结论为长期增长。

曾按用户给出的 H.264 1920×1080 摄像机使用本地 Gateway、RTSP 输出、本机 FFmpeg 和 denoise/dehaze/eq/text 滤镜链测试 20 秒，输出 500 帧，报告 25.67 fps、speed 1.03x。该测试证明这台 1080p 输入在这台工作站上可实时处理。现场 4K filter-1 配置为 h264_nvenc，输入 25 fps、filter fps 0 跟随输入，含 denoise、dehaze、eq、text。4 次 sender 会话约 5–7 fps 的结果提示 4K 像素处理/编码是可能的降速环节，但输入设备、CPU/FFmpeg构建、NVENC驱动和输出测量环境不同，尚不能归因到单个滤镜或硬件。

状态质量诊断在 v0.8.2-dev 增加模板帧率随访字段，并在持续单会话达到 10 秒后，将滤镜分支实测写出 FPS 与当前输入/模板上限比较。低于 60% 会显示处理吞吐提示，输出停帧检测优先级更高。TestFilteredTargetRateUsesInputAndTemplateCaps 和 TestStatusIncludesQualityAdvisoriesAndRecordingSnapshot 覆盖该逻辑。当前现场无活动点播，所以没有现场触发这条滤镜降速提示。

本机登录页面截图、真实摄像机画面和临时登录码未加入仓库。HTTP LAN 预览并未访问已提供的外部 FLV 播放端点。Linux 1080p 滤镜回归和 sender SIP/RTP 记录不能证明 Windows 平台页面成功解封装/解码。


## 2026-12-26 场景工作区多选、网页热点和 v0.8.3-dev 本机交付

本轮 Standard / Linux amd64 的 go test -p 1 -count=1 ./... 与 go test -p 1 -race -count=1 ./... 均为 875 项、28 个包通过。-tags=lite race 为 619 项，-tags=liteweb race 为 621 项，go vet -p 1 ./...、嵌入 Web JavaScript 与 smoke 脚本的 Node 语法检查、git diff --check 均通过。

场景图层新增最多 64 UTF-8 字节的 group 元数据。Studio 支持 Shift/Ctrl/⌘ 多选、分组/取消分组、批量显隐与锁定、删除和组内同步拖动。测试核对百分比位置与关键帧坐标同步、撤销/重做以及 locked sibling 不随动。该字段未进入 FFmpeg 图生成和编码路径。

Director 场景每个最多 16 个网页交互热点。配置校验拒绝越界、零面积、重复 ID、重叠区域、未知动作及不存在的 scene target。工作台把按钮叠加在浏览器预览画布上，允许切换已配置场景或通过同源、带 Bearer 认证的 /api/workflow/input 触发已配置工作流入口。热点是 DOM 控件，不属于 FilterLayer，不写入视频像素，不创建处理 worker。

scripts/director-smoke.cjs 使用真实嵌入页面、Chrome、状态化假 API 与变化 MJPEG 帧，覆盖图层分组、批量操作、关键帧位置撤销/重做、场景切换热点、工作流事件请求、390 px 窄屏和 reader 回收。通过摘要为 9 次场景触发，其中 1 次来自热点、5 次取消、3 次续期，1 条热点工作流事件，编辑预览本身没有额外触发。

scripts/workflow-smoke.cjs 在真实本机 Gateway 配置并执行热点工作流节点，验证 /api/workflow/input 最终写入有 TTL 的工作流变量，同时点击第二热点向真实 Gateway 发送已配置场景命令。测试帧由本地浏览器路由提供，不能作为摄像机、GB 平台或接收端播放证据。此测试没有连接现场摄像机、SIP registrar 或真实 GB 播放器。

v0.8.3-dev 使用 scripts/package.sh 为 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64 分别构建 Standard/Lite-Web/Lite 共 18 个无 CGO 包。18 个 SHA-256 校验、ZIP/TAR 完整性、嵌入 README/中文运维与验收文档、Windows 安装模板和凭据模式扫描通过。Linux amd64 Standard version 输出 v0.8.3-dev。产物位于本机 /tmp/streambridge-packages-v083-hotspots。

Windows 当前现场仍为 v0.8.2-dev，计划任务 Enabled/Running，监听 0.0.0.0:18080。当前会话无可安全注入的 Windows SSH 登录渠道，v0.8.3-dev 未部署，不能据此更新现场版本或声称现场热点功能已验证。


## 2026-12-26 多轨 PTS 偏移与 v0.8.4-dev 本机交付

关键帧 schema 新增 per-layer offset_ms，范围 0–3600000 ms。Filter graph 在非零偏移时将该延迟折算进当前 worker 的扩展 90 kHz PTS 表达式，零偏移路径保持原表达式。它不会创建 Go timer/goroutine 或新增 worker。TestAnimatedTracksCanStartOnSharedSceneTimeline 通过 FFmpeg 编码/解码检查首秒保持首帧、轨道中段变化、最终位置及 PTS 连续。config tests 覆盖 YAML/JSON、负值与上限，director-smoke 在 Chromium 1366/390 px 保存 500 ms offset 并覆盖时间线播放头。

最终源码 Standard 与 race 均为 878 项 / 28 包通过，Lite race 621 项，Lite-Web race 623 项，go vet、所有 JavaScript/smoke 语法检查与 git diff --check 通过。editor-smoke、director-smoke、workflow-smoke 与 digital-view-smoke 均使用 v0.8.4-dev Linux Standard 包复测通过。workflow-smoke 的热点动作在真实本机 Gateway 上将变量写入流程和导演 set 命令均通过，MJPEG 画面来自测试路由。

v0.8.4-dev 通过 scripts/package.sh 重新打包六个平台、三种版本共 18 个无 CGO 归档。SHA-256、ZIP/TAR 完整性、包内安装模板/中文文档和凭据模式扫描通过。Linux amd64 Standard version 输出 v0.8.4-dev。产物位于本机 /tmp/streambridge-packages-v084-final。

Windows 当前仍运行 v0.8.2-dev。SSH 公钥认证检查返回 Permission denied，本会话没有可安全注入的 Windows 登录渠道。v0.8.4-dev 未部署，Windows 局域网 Web 访问与启动任务配置没有在本轮重写，也没有现场热点或 offset 验收记录。


## 2026-12-26 多轨导演时间轴总览浏览器验收

导演图层栏下方新增全场景动画轨道总览，列出所有有关键帧的图层、共享播放尺、循环关键帧标记及各轨 offset 延迟区。选择轨道会切换右侧图层属性，调整延迟或循环参数会即时重绘总览并更新场景时长。原有单层 canvas 预览仍是编辑近似渲染，并不代表多层 FFmpeg 全合成结果。

真实 Chromium 1366 px 桌面与 390 px 手机视口运行 NODE_PATH=/tmp/streambridge-node-tests/node_modules STREAMBRIDGE_TEST_BROWSER=/usr/bin/google-chrome node scripts/director-smoke.cjs 通过。测试创建两条不同 offset 的轨道，核对起点标签、共同时长、轨道选择、共享播放头与时间显示；同时验证页面无横向溢出、窄屏播放头至少 150 px、预览取消后 reader 归零且无页面异常。浏览器 smoke 共 9 次导演触发、5 次取消、3 次续期、4 次配置保存。

第一轮验收发现轨道属性 input 修改后总览保持旧延迟。修复为属性更新时只重绘时间轴和当前动画编辑预览，保留焦点及图层编辑 DOM；回归已通过。一次窄屏验收还发现共享滑块仅 137.6 px，收窄轨道名/时间列并减小列间距后通过。

此项只涉及工作台编辑 UI。没有增加媒体 worker、定时器、goroutine、编码器或持续状态，媒体常驻/每目标成本不变。工作区未重新打包或部署，此证据不代表现场工作台已更新，也不证明 GB 接收端播放。


## 2026-12-27 动画轨道、图片运镜与裁剪平移回归

关键帧 schema 增加 image-only 的 scale 0.1–4 与 rotation -360–360 度。crop 层可在固定输出宽高内按可移动范围平移。text/clock/image 位置与透明度原语义保持。FFmpeg filter graph 为 scale/rotation 动画保留并复用单张已解码图，在同一滤镜进程内按输入 FPS 驱动图片 loop，帧率上限 240。缩放受输出尺寸约束，动态旋转在旋转前限制输入对角线以控制临时画布峰值。未新增摄像机拉流、Go worker、定时器或 goroutine。图片 scale/rotate 有逐帧 CPU 代价，低配设备预算尚未实测。

标准测试共 882 项通过，`go test -p 1 -count=1 ./...` 与 `go test -p 1 -race -count=1 ./...` 均通过 28 个包。Lite race 621 项、Lite-Web race 623 项通过。`go vet -p 1 ./...`、所有嵌入 Web/Playwright JavaScript 语法检查和 `git diff --check` 通过。

首次并行运行三个 race edition 时，Standard 中一个 SIP 测试报告本地随机 UDP 端口 bind 失败；其余两个 edition 通过。随后 Standard race 单独串行重跑完整 28 包，882 项全部通过。

Filter FFmpeg encode/decode tests 覆盖图像缩放与 90 度旋转的中间/最终画面边界、crop X/Y 帧间平移、固定输出尺寸、PTS/DTS 连续以及 crop 后续隐私 mask 保持黑像素。config tests 覆盖 YAML/JSON round-trip、scale/rotation 范围、非法类型、crop opacity 拒绝和时间边界。

缩放/旋转和裁剪/遮罩像素用例各重复 10 次通过。动态 rate 单测覆盖 29.970029 fps 的小数保持、0.5 fps、输出限帧和最大 240 fps 边界。暂未使用 4K/高帧率硬件现场样本测 transform CPU/RSS。

本机 Go benchmark 在 Intel Core i7-10700K 3.80 GHz、Linux amd64、Go 1.27.5、FFmpeg 4.4.2 上执行 `go test -p 1 -run '^$' -bench '^BenchmarkAnimatedImageTransform4K$' -benchtime=5x -benchmem -count=3 ./internal/filter`。合成 H.264 源为 3840×2160 10 fps，滤镜输出仍为 4K/10 fps，叠加 320×180 的中心图片，比较静态图与 scale 1→1.5 / rotation 0→45 度。静态三轮为 725–755 ms/op、13.48 MiB/op、314–318 allocs/op；scale+rotate 为 782–804 ms/op、13.75 MiB/op、363–366 allocs/op。按 10 帧/次计算，两路都超过样本的 10 fps，平均墙钟时间增加约 6%。这是单一工作站和短合成样本，非低配设备或热稳定性门槛。另 `/usr/bin/time -v` 单次命令峰值 RSS 为 225.6 MiB，统计范围涵盖 `go test` 与其 FFmpeg 子进程，无法归因到滤镜进程自身。

真实 Chromium director-smoke 覆盖桌面/390 px、共享多轨 offset、时长、选轨、播放头、缩放/旋转、crop pan、静态裁剪位置保留、100 次循环只绘制一周期关键帧标记、窄屏刻度端点对齐、无溢出与预览取消回收。editor-smoke 桌面与移动通过。workflow-smoke 和 digital-view-smoke 通过。另 `TestDirectorBrowserAgainstLiveGateway` 启动本机 Gateway、生成的 loopback H.264 RTSP camera、处理输出 reader 与 Chromium，检查预览变化像素、遮罩、在播应用、场景切换/恢复、单次预览请求和取消回收；读取 89 个不同内容访问单元，最大 gap 705 ms。此处是本机生成源，不是真实摄像机或 GB 平台。

v0.8.6-dev 六平台、三 edition 的 18 个无 CGO 发行归档在本机校验目录重建并通过校验。18 项 SHA-256、ZIP/TAR 完整性、包内 LICENSE/第三方通知/运维文档检查、RTSP 账号 URL/访问签名/GitHub token 特征扫描通过；Linux amd64 Standard/Lite/Lite-Web version 子命令均为 v0.8.6-dev。v0.8.6-dev CI 的像素验收矩阵增加了动画轨道偏移、图片缩放旋转、裁剪平移和帧率时间轴测试，固定成功数量为 25 项。

Windows 现场仍是已记录的 v0.8.2-dev，v0.8.6-dev 未部署。本轮没有部署或访问真实 GB 平台、真实摄像机或 ONVIF。新动画的 4K/高帧率 CPU/RSS、实际 GB 接收端持续解码和 Android WebView 尚未验证。

现场服务器只读 TCP 检查确认 10.126.126.11 的 22 与 18080 端口可连接，但本机 ssh-agent 没有身份、Git 无 credential helper，也没有可用的安全凭据通道。本轮没有通过 SSH 登录、读取现场状态、替换二进制或重启服务。GitHub origin 使用 HTTPS，本机同样没有 credential helper/token 环境变量或 SSH 身份。一次 `GIT_TERMINAL_PROMPT=0 git push origin main` 失败并提示无法读取 HTTPS 用户名。本轮源码已提交到本地 `main`，提交在 `origin/main` 之后，凭据安全接入后仍需推送。

## 2026-12-26 主备恢复回切与 v0.8.7-dev 回归

主备 RTSP 输入支持在备用源工作期间按 5–3600 秒周期检查主路，默认 30 秒。DESCRIBE 探测只检查 H.264/H.265 视频轨，不 SETUP 或 PLAY 第二路媒体。主路恢复后切换当前媒体连接，从参数集完整的随机访问帧恢复，并沿用同一扩展 PTS 时间线。探测失败会保留备用出流并按间隔重试。每个正在使用备路的 source 增加一个 probe watcher goroutine，单次最多建立一个短时 RTSP 控制连接；不增加媒体 worker、PS 编码或持续媒体带宽。

认证状态 API 与来源状态卡片提供 `primary_probe_attempts`、`primary_probe_failures`、`primary_probe_last_attempt_unix_ms`、`primary_probe_last_success_unix_ms`。未配置备用源时这些可选 JSON 字段省略，不增加媒体帧路径的分配或轮询。

fake RTSP 的主备测试连续 5 次通过，覆盖主路连接中断、主路 DESCRIBE 拒绝期间备用继续出帧、主路恢复后的重新 PLAY、实际主备 NAL 内容 marker、Discontinuity/随机访问帧、PTS 单调、状态 API 探测计数和正常关停。对应 `go test -race -count=5 -run '^TestRTSPSource(ReturnsToRecoveredPrimary|FailsOverDuringPlaybackWithoutResettingTimeline|SwitchesToConfiguredBackup)$' ./internal/source` 通过。`primary_probe_seconds` 的 0/默认、5 秒下界及 3600 秒上限由 config tests 覆盖。

工作台因保密会隐藏已保存的备用 RTSP 地址。当前 Standard Gateway 的 Playwright 编辑 smoke 验证脱敏占位下默认值 30 秒、移除备用地址时隐藏设置、输入新备用地址时显示默认值、修改为 60 秒后保存/重载保持。桌面与移动两套视口通过。滤镜库浏览器覆盖 12 个预设，其中黑白、镜像、降噪、去雾和 Logo 水印实际创建副本、运行配置校验并删除临时草稿，确认选择/临时复制不绑定输出、不改变已保存配置。该验证重建了当前源码 Gateway，不读取真实 RTSP 地址。

当前完整 Go 回归中 Standard、Standard race、Lite race 与 Lite-Web race 分别通过 28 个包，`go vet -p 1 ./...` 通过。当前编辑工作区二进制下，editor-smoke 桌面/移动通过；director-smoke 9 次场景触发、5 次取消、3 次续期、16 种图层入口通过，320/390/768 px 页面宽度均无页面级横向溢出，场景库和图层条的内部横向滚动已明确识别；digital-view-smoke、variables-smoke、workflow-smoke 桌面与移动通过；`TestDirectorBrowserAgainstLiveGateway` 使用本机 Gateway、生成 RTSP fixture、FFmpeg 与 Chromium 通过。该 live integration 仍是本机 fake source，不证明真实摄像机、GB 平台或外部播放器互操作。

PS/RTP 复用回归通过，`go test -run '^TestPSBuffer' ./internal/media` 通过。Go 1.27.5/Linux amd64/i7-10700K 的 `BenchmarkProgramMuxerFanout` 连续三轮 H.264+G.711A 为 52.5–53.5 µs/op、0 allocs/op，H.265+G.711U 为 46.2–50.1 µs/op、0 allocs/op。以上 benchmark 由两个同步 fake subscriber 读取共享帧，不含网络和 FFmpeg 子进程。标准版独立 Mux benchmark 每秒样本约 10k–16k ops，因返回独立拥有载荷而约 329–591 KiB/op、225 allocs/op，不能和池化 fanout path 混为一项指标。

v0.8.7-dev 无 CGO 包覆盖 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64 的 Standard/Lite-Web/Lite，共 18 个归档。`sha256sum -c SHA256SUMS` 18 项通过，ZIP/TAR 归档完整、LICENSE 和第三方通知存在。扫描未发现 GitHub token、签名播放地址、RTSP/GB/ONVIF/Windows SSH 凭据特征。Linux amd64 三个版本子命令均报告 v0.8.7-dev。安装包当前位于 `/tmp/streambridge-packages-v087`。

本轮源码和包尚未部署到 Windows；现场仍只记录 v0.8.2-dev。没有访问真实 GB 平台/摄像机，没有运行真实 ONVIF PTZ，也没有验证平台 FLV 的浏览器持续解码。GitHub Actions 在线运行与 Git push 未完成。


## 2026-12-26 活动滤镜重启后的动画 PTS 连续性

含关键帧图层的 Standard filter variant 持有一个 mutex + 两个状态字段组成的小型 `AnimationClock`。静态模板不分配/常驻该状态。它按 rendition 存在，不为每帧分配数据、不创建 goroutine/timer。FFmpeg/decoder worker 重启或输入 Discontinuity 后，从当前扩展输入 PTS 减去该 rendition 原点来继续关键帧求值；替换模板或 Director 有效场景重配置后，旧 worker 退出再重置相位。无输出 reader 时 worker 空闲关闭，同时清空动画时钟，下次会话从首帧开始。

`TestAnimatedTimelineContinuesPhaseAcrossFilterWorkerRestart` 构造源 PTS 0 和 45,000 tick 两段输入，各自都从 encoder 本地 PTS 0 起步。第二段解码实际 PNG 像素须位于媒体时间 500 ms 对应的中点关键帧位置。测试同时检查新模板 reset 和输出编码 PTS 仍从 0 起步。`TestVariantAnimationClockPreservesEncoderRestartAndResetsChangedTemplate` 连续 5 轮验证 app rendition 状态跨 process restart 延续，明确模板变化 reset。`TestAnimationClockOffsetDoesNotAllocate` 检查热路径 offset lookup 为 0 allocs/op。三项被加入 GitHub Actions Standard visual/phase test jobs。该范围处理 filter worker/输入重启的动画 phase，不表示场景内其他媒体控制状态持久化。

## 2026-12-26 v0.8.8-dev 动画相位连续性构建

在 Standard 共享滤镜 rendition 增加 per-rendition 扩展媒体 PTS 原点。FFmpeg encoder/redecoder worker 重启和输入 discontinuity 在同一活动模板内延续关键帧相位。有效 filter/Director 配置变更先等待旧 worker 收尾再重置，最后一个 output reader 释放后时钟清空。每个活动模板增加一个约 24 B 的同步状态对象，只有 FFmpeg worker 启动、场景应用和空闲回收时读取或更新，不参与逐帧、每目标或 PS 封装路径；不新增后台任务或闲置 FFmpeg 子进程。Lite/Lite-Web 保持无滤镜代码路径。

此变更之后 `go test -p 1 -count=1 ./...`、`go test -p 1 -race -count=1 ./...`、`go test -p 1 -race -tags=lite -count=1 ./...` 和 `go test -p 1 -race -tags=liteweb -count=1 ./...` 均在 28 个包通过，`go vet -p 1 ./...` 通过。CI 固定 25 项 Standard 解码/隐私视觉测试本机重跑通过。另跑 `TestAnimatedTimelineContinuesPhaseAcrossFilterWorkerRestart` 与 `TestVariantAnimationClockPreservesEncoderRestartAndResetsChangedTemplate`，FFmpeg 实际图片像素与 rendition state 持续性均通过。
v0.8.8-dev 的发行包包含上述实现与文档，已重建。Windows、ARM 和低配 CPU/RSS 实机尚未验收。源码与新发行归档尚未部署到 Windows。

## 2026-12-27 超预算帧恢复与 8 MiB AU 输入边界

队列字节预算的额外保留仅适用于随机访问帧。过去的队列历史标记把任何单个达到或超过字节预算的 AU 都视为可保护帧，这可能让超预算预测帧后的普通视频继续占用队列预算。现在只为 `Random` 帧设置随机访问保护标记；`oversized_frames` 仍统计所有达到或超过预算的访问单元，`overflows` 记录后续实际清队列。普通预测帧不获额外字节预算。

`TestOversizedPredictiveFrameDoesNotGetRandomAccessBudget` 和 `TestAccessUnitQueueDoesNotProtectOversizedPredictiveFrame` 分别验证 PS 与编码单元分支会清除超预算预测帧、保留后续帧并标记恢复。`TestQueueRetainsAtMostOneBudgetSizedRandomAccessFrame` 和 `TestAccessUnitQueueRetainsAtMostOneBudgetSizedRandomAccessFrame` 确认每队列只保留一个额外大随机访问帧。工作台诊断文案已说明达到或超过预算的统计语义和 8 MiB AU 拒绝结果，`editor-smoke.cjs` 检查真实 DOM 状态卡片与 2048 KiB/500 ms 表单默认值。


完整 AU 8 MiB 上限使用分片累计边界加解码后校验。H.264/H.265 分片按扩展 RTP 时间戳累计，最多保留 8 MiB + 64 KiB 分片负载，超限时停止交给 RTP decoder 并丢弃该时间戳剩余分片；完整解码 AU 以 Annex B 起始码计算且不得超过 8 MiB。超限 AU 在参数集缓存前检查一次，以免把超大 SPS 复制进缓存；拼接参数集后的 AU 再检查一次。Fanout 在有活动订阅者时拒绝超限访问单元，PS muxer 也拒绝大 AU。被丢弃的视频会使对应已活动分支的积压清空、下一帧标记恢复并提高关键帧请求 epoch。Source/status 增加 `oversized_access_units`，指标为 `streambridge_rejected_oversized_access_units_total`。

`TestVideoTrackRejectsFragmentedAccessUnitAboveBound`、`TestVideoTrackRejectsDecodedAccessUnitAboveEightMiB` 和 `TestVideoTrackAcceptsAccessUnitExactlyAtEightMiB` 覆盖输入分片、解码边界和合法精确上限，并确认超大 SPS 不会进入参数集缓存；fanout 和 PS muxer tests 覆盖超限拒绝与恢复计数。PS 与 AU 队列还限制连续大关键帧只保留一个额外大随机访问帧。队列定向 race tests 连续 10 轮通过。

## 2026-12-27 AU 元数据池与最终复验

未设置或填 `0` 的 `queue_max_kib`/`queue_max_ms` 现在默认分别为 2048 KiB 与 500 ms，配合现有 64 帧上限。字节、帧数、年龄中任一超限只清空对应订阅队列并从随机访问帧恢复。每个目标最多保留一个达到或超过预算的随机访问帧，新的大随机访问帧会替换旧帧；普通预测帧不获额外预算。

编码 AU 的 NALU/payload 切片保持只读引用。一个访问单元在 source fanout 创建一个小 metadata wrapper，所有目标队列共享它，最后一个队列 reader 释放时清空后归还到容量 256 的对象池。这个池最多保持约数十 KiB 的空 metadata，不延长 AU 负载引用；在途 wrapper 数由输入帧和有界订阅队列决定。最终双订阅 H.264 AU fanout `BenchmarkBoundedAccessUnitFanout` 为 0 allocs/op、287–298 ns/op。PS mux 与双目标有界 fanout 也为 0 allocs/op，H.264/G.711A batch 为 61.8–64.6 µs，H.265/G.711U batch 为 52.9–54.2 µs。以上只测本机内存 fanout，不含 socket、FFmpeg 和播放器。三个分配/引用/500 次取消测试通过。

最终源码 Standard/race 各 910 项、Lite race 646 项、Lite-Web race 648 项，均 28 packages 通过。`go vet -p 1 ./...`、`git diff --check` 和所有编辑器/脚本 JavaScript 语法通过。`TestDirectorBrowserAgainstLiveGateway` 通过本机 Gateway、loopback fake H.264 RTSP、FFmpeg 和 Chromium。editor-smoke 的 1366×900 桌面与 390×844 手机通过；director-smoke 9 次场景触发、5 次取消、3 次续期、16 类图层入口通过，320/390/768 px 无页面级横向溢出；digital-view smoke 9 次触发、5 次取消、巡航和离页停止通过；variables smoke 检查 API、TTL、XSS 文本与取消；workflow smoke 的 1366 px/390 px 流程通过。所有媒体均为本机 fake source/生成帧，不证明摄像机、GB 平台或外部播放器互操作。

2026-12-27 新增 H.265 GB fake 播放组合。`TestRTSPH265SourceToGBDecodedPlayback` 经 loopback RTSP server、gortsplib HEVC RTP encoder、真实 `source.RTSPSource`、PS mux、fake GB SIP INVITE/ACK/BYE 和 RTP sink，再由独立 FFmpeg 解码。H.265 Main 320×240/25 fps GOP25 + G.711 μ-law，四轮随机 GOP 中途点播共 64 帧逐帧一致且持续变化。`TestFilteredH265ToGBDecodedPlayback` 也从 loopback fake RTSP/RTP 输入开始，经过 Standard `source.RTSPSource`、FFmpeg H.265→H.264、PS mux 和 fake GB SIP/RTP，GOP 中途加入后独立解码 16 帧且 RTP PTS 递增，μ-law payload 留在 PS。三条完整 RTSP 源路径 race 连跑三轮通过，BYE 后 source/滤镜/目标订阅回收。`TestDecodedPlaybackH265` 另外复测 synthetic AccessUnit 到 raw HEVC GB sink。

`TestRTSPH265BFramesSourceToGBDecodedPlayback` 生成含 2 个 B 帧的 Main profile 码流，按 ffprobe 读取的 PTS/DTS 设置 RTSP RTP timestamps，送入真实 source PTS/DTS 扩展、PS mux 和 fake GB RTP。GOP 中途加入后收集 26 个访问单元，PS/RTP decode-order 数据经 FFmpeg 解码后按 display-order hashes 对照，全部匹配。fake GB RTP 各访问单元的 RTP PTS 增量与对应输入 PTS 增量误差在 180 tick（2 ms）内。此 B-frame test 以 `-race -count=10` 通过。所有结果是本机 fake peers，不代表真实摄像机/平台或浏览器互操作。

含 GB H.265 播放回归的测试包另以 `CGO_ENABLED=0` 成功交叉编译为 Windows amd64 与 Linux ARMv7 测试二进制；这里只核对编译，不声称两种系统实机执行。

另跑 `STREAMBRIDGE_TEST_4K=1 go test -v -count=1 -run '^TestMain10Live$' ./internal/filter`，FFmpeg 生成的 H.265 Main10 3840×2160/25 fps 码流 14.01 Mbit/s、最大 AU 174 KiB，经本机 libx264 实时滤镜处理为 H.264 1280×720/25 fps，4 秒窗口输出 97/100 视频帧、2.68 Mbit/s，G.711 μ-law 193/200 包；首帧 159 ms，最大帧间隔 104 ms，最大处理延迟 256 ms，最大音画时间戳差 60 ms。解码后 97 帧哈希全部不同。此为合成样本/本机 CPU/FFmpeg，不代表用户摄像机参数或 GB 接收端播放。

`TestRepeatedPlayback` 通过 4 分钟本机 fake SIP/RTP soak；加长 `-timeout=35m` 后，30 分钟 soak 完成 36,000 通、无队列溢出。运行阶段 live heap 最高 5,275 KiB、runtime sys 29,142 KiB、RSS 最高 26,752 KiB，handles 10、goroutines 6；SIP timer settle 后 heap 1,264 KiB、runtime sys 29,142 KiB、RSS 26,096 KiB；网关关停后 heap 1,233 KiB、RSS 24,348 KiB、handles 9、goroutines 2，文件描述符 10→10。它是 Linux 本机假 SIP/RTP、只测进程自身，未启动 FFmpeg，不代表真实接收端、Windows PrivateBytes 或现场网络趋势。

Windows Standard 安装脚本给服务配置受 ACL 保护的 `%ProgramData%\StreamBridge\assets` 目录并注入专用 Environment；systemd/macOS 模板也配置隔离素材目录。Linux 本机未执行 PowerShell 安装流程，Windows 模板在本轮包内但未现场执行。Windows 现场仍为历史核实版本，当前包尚未部署。

此前检查时 SSH 端口超时，本机 `ssh-add -l` 无可用身份。2026-12-27 12:56 UTC 最新只读复查确认 Windows TCP 22 和 18080 可连接；工作台 GET `/` 返回 200，未认证 `/api/status` 与 `/api/health` 返回 401。SSH batch key authentication 返回 Permission denied，agent 无 identities。没有上传包、登录、改配置或重启服务，现场当前二进制版本无法重新核实，最近历史核实版仍为 v0.8.2-dev。需要通过安全凭据渠道提供 SSH key 或受限凭据注入，才能继续已授权的 Standard 更新和现场验收。

2026-12-27 摄像机只读探测：本机配置 `configs/gateway.local.yaml` 权限为 0600，但 `go run ./cmd/gateway validate --config configs/gateway.local.yaml` 报告必需的 `CAMERA_RTSP_URL` 环境变量未设置。摄像机 RTSP TCP 554 可连，未带凭据的只读 ffprobe 未读取到媒体流。没有成功认证、接收视频帧或尝试云台控制。该状态说明当前 shell 无法按本机配置进行带凭据的开发验证，不能把 TCP 连通写成摄像机播放通过。随后用最终源码包内 Linux amd64 Standard 二进制运行 `scripts/editor-smoke.cjs`，Chromium 1366×900 桌面和 390×844 手机流程通过，包含 Logo 上传/选择/登录预览、滤镜预设、配置保存与工作流闭环，浏览器无测试失败。用本机样例配置和 fake API，不读取摄像机或 GB 平台媒体。截图复核发现测试的全页截图把吸顶栏放在当前滚动位置，已修正 `captureLayout` 在拍摄时归顶并恢复位置，修正后的桌面/手机 smoke 再次通过。Ubuntu 未部署；没有连接真实 GB 平台或发送 ONVIF PTZ 命令。GitHub Actions 在线运行和 git push 也未完成。

最终源码 `v0.8.9-dev` 的 Standard/Lite-Web/Lite 无 CGO 发行包覆盖 Linux amd64/arm64/ARMv7、Windows amd64、macOS amd64/arm64，共 18 个，位于 `/tmp/streambridge-packages-20261228-readonly-final`。每包附 CycloneDX 1.5 `sbom.cdx.json`，按该版型和目标 OS/架构实际 `go list -deps` 结果生成。Linux amd64 样本分别包含 Standard 39、Lite 20、Lite-Web 20 个第三方 Go 模块，计数随平台依赖可能变化。SBOM 根组件关系涵盖入口和所有项目内部包直接使用的第三方模块，组件依赖边均引用包内组件。

2026-12-27，`scripts/write-sbom.py` 生成模块依赖图，`scripts/audit-packages.py` 检查 SHA-256、归档路径/链接、必需文件、秘密特征和 SBOM 组件引用；相关 7 个 Python 单测通过，覆盖 CycloneDX module graph/determinism、TGZ/ZIP 包结构、Windows executable 文件清单、checksum、SBOM references、credentials 和 tar/zip traversal/symlink 拒绝。`scripts/package.sh` 在发布到输出目录前先审计临时归档。本机最新按完整源码/文档重建的 18 个包全部通过审计，SHA 清单、包内必需文件和 Linux amd64 三版的 `v0.8.9-dev` 版本命令均核对通过。真实秘密值不会作为检查输出内容。发布签名、在线 GitHub Actions 和可信构建身份仍未完成。上述是交叉编译与归档检查，不表示 ARM/Windows/macOS 实机运行。


## 2026-12-27 Windows Standard v0.8.9-dev 与 FLV 播放链路

Windows Standard 更新使用本机 v0.8.9-dev Windows amd64 归档中的二进制。暂存文件 SHA-256 与归档候选一致，部署后版本命令为 v0.8.9-dev，旧二进制保留为回滚副本。计划任务 StreamBridge 的 Boot trigger 存在且 Enabled/Running。受限登录文件的 SHA-256 更新前后不变。

部署健康门禁通过。摄像机 camera-119 为 H.264、3840×2160，部署期间视频帧计数从 273 增长到 323。目标 platform-119 注册成功。部署后复核显示输入约 25 fps、0 丢包、帧数继续增长，target-119 registered、活动会话 0。工作台监听 0.0.0.0:18080。从同网段本机访问根页面返回 HTTP 200，未认证状态 API 返回 401，登录文件认证状态查询成功。

用用户提供的 FLV 链接进行了有限读取，签名 URL 不写入仓库、日志或本文。8 MiB 样本返回 HTTP 200 和 video/x-flv，FFprobe 识别 H.264 Main、3840×2160、25 fps。FFmpeg 从样本解码 50 帧，50 帧哈希均不同，说明样本内容持续变化。

Chrome 直接导航到该 FLV 链接时收到 HTTP 200 和 video/x-flv，浏览器启动下载，没有创建 video 元素。这解释了直接把 FLV URL 输入浏览器时不显示播放画面的现象。该结果不验证平台提供的上层播放器页面。平台页是否使用 FLV.js/MSE、播放器是否持续渲染，以及音画同步仍待在该页面观察。短时请求结束后的 Windows 状态显示活动 GB 会话为 0，输入帧继续增长，target-119 保持 registered。

工作台桌面 1366×900 与手机 390×844 的 Chromium editor smoke 通过，品牌页、Logo 上传/选择/预览/保存/重载及滤镜预设流程覆盖。使用本机 fake config/API，不包含现场配置或凭据。


Windows v0.8.9-dev 工作台的真机 LAN 预览回归使用本机 Chrome 138 和 camera-119。8 秒内 16/16 次网格像素采样各不相同，预览报告画面变化，页面异常 0。点击停止后 source sessions 和 platform-119 sessions 都回到 0，输入帧仍递增，FFmpeg 子进程回到 0。停止后的单次资源读数为 WorkingSet 27.3 MiB、PrivateBytes 59.7 MiB、Go live heap 4.17 MiB、runtime sys 22.25 MiB、goroutines 18、handles 252。它是一次短时样本，不是长期趋势或泄漏结论。

用户提供的顶层平台页以未认证状态加载 HTTP 200，页面中存在一个 video 元素和登录控件，浏览器脚本错误为 0。此次未提交平台网页登录表单。已单独对该用户提供的 FLV 端点进行短样本解码，并确认 Chrome 直接导航会下载 FLV。完整平台网页播放器、用户认证后的持续渲染和音画同步仍待验收。


2026-12-27 22:13 UTC，刷新归档中的 Windows Standard 二进制再次部署。当前 v0.8.9-dev 文件 SHA-256 为 5336ca61590f156f482cd50e65e11a4d2011dd3c596e3a19941d7ff3ea5de8c2，与刷新归档候选一致。使用隔离 GOCACHE 再构建 Windows amd64 Standard，得到相同 SHA-256。旧的 v0.8.9-dev 可执行文件保留为回滚副本。计划任务 Running/Enabled，Boot trigger、0.0.0.0:18080 监听、根页面 HTTP 200、未认证状态 API 401、摄像机帧增长、target-119 registered 和登录文件 SHA 不变均再次通过。

刷新后版本的 4K LAN 预览使用覆盖画面 24 个网格位置的像素采样，8 秒内 16/16 组采样值不同，canvas 为 960×540，页面脚本错误 0。停止预览后摄像机与 GB 目标会话均为 0、FFmpeg 子进程为 0，输入 H.264 4K 流继续增长，目标仍为 registered。


## 2026-12-27 当前工作区最终复验

使用 Go 1.27.5 串行重新运行当前工作区，Standard 与 Standard race 各 910 项通过，Lite race 646 项、Lite-Web race 648 项通过，均覆盖 28 个包。go vet、所有嵌入式 JavaScript node --check 和 git diff --check 通过。package audit 的 7 个 Python 单测通过。

真实 Chromium 工作台回归使用 Playwright。editor-smoke 的桌面 1366×900、手机 390×844 流程通过，状态页新增工具栏位置和页面宽度检查。director-smoke 覆盖 9 次触发、5 次取消、3 次续期、16 类图层入口，320/390/768 px 页面无横向溢出。digital-view-smoke 覆盖 9 次调用、5 次取消和巡航回收。variables-smoke 覆盖 14 次 API 调用、TTL、XSS 文本和请求取消。workflow-smoke 的桌面/移动流程通过。TestDirectorBrowserAgainstLiveGateway 使用真实本机 Gateway、FFmpeg、loopback fake RTSP 和 Chromium 通过。所有这些 fake Gateway 媒体测试均不代表用户摄像机或真实 GB 接收端。

运行 scripts/package.sh 重建六个平台、三版型共 18 个无 CGO 包到 /tmp/streambridge-packages-20261228-readonly-final。每包有版型/平台专属 CycloneDX 1.5 SBOM。发布目录的 SHA、归档结构、包内必需文件、SBOM 引用和秘密特征扫描通过。Windows Standard 使用隔离 GOCACHE 再构建一次得到相同 SHA-256 39f862e6a481db49e8387b978a9670e2bd1f59f77f52e46928b554ba0612aa38。

Windows Standard v0.8.9-dev 已于 2026-12-27 22:13 UTC 用当前归档候选更新，现场二进制哈希与归档一致。计划任务 Boot trigger、Enabled/Running，Web 监听 0.0.0.0:18080。登录文件哈希不变。部署门禁与随后复核都显示 camera-119 H.264 3840×2160 输入持续增长、0 丢包，platform-119 registered。LAN 根页面 HTTP 200、未认证状态 API 401。刷新后版本使用 Chrome 对 4K LAN 预览进行 8 秒网格采样，16/16 组样本均不同，页面脚本错误 0。停止后 source/target sessions 均为 0，FFmpeg 子进程为 0。

用户提供的 FLV 端点有限 GET 返回 HTTP 200 和 video/x-flv。FFprobe 识别 H.264 Main、3840×2160、25 fps，8 MiB 样本经 FFmpeg 解码 50 帧且 50 个哈希不同。Chrome 直接打开 FLV 会下载文件并且不创建 video 元素。用户提供的上层平台网页未认证加载 HTTP 200，页面显示一个视频元素和登录控件，本轮停留在该页面，未提交登录表单。真实播放器登录态、连续渲染与音画同步仍待在用户平台账号下完成。


## GitHub 推送状态

本轮验收记录和状态文档已提交到本地 main。使用已授权凭据执行一次 git push，远程调用在 GnuTLS TLS 握手阶段失败，push 退出码 128。没有重复重试。最后一次已确认的远端 main 提交是 907f5f7，当前提交的远端接收状态待网络恢复后核验。


## 2026-12-27 FLV 60 秒持续解码与点播回收

对用户提供的已签名 FLV 端点执行 60 秒有界 HTTP GET，并实时将响应送入本机 FFmpeg，不将视频样本落盘。共传输约 106,233,856 字节，video/x-flv，FFmpeg 以 1 fps 输出 60 个解码样本，60 个帧哈希均不同，进程退出码 0。此样本说明平台端点在该窗口中持续输出可解码、内容持续变化的 H.264 视频。抽样解码并不代表原始 25 fps 每帧全部被验证，也不核验音轨同步。

样本结束后紧邻的 Windows 状态采样仍观察到 1 个已确认 GB 会话。随后约 5 秒后的状态采样显示摄像机/平台会话均回到 0，源继续以约 25 fps streaming、0 丢包，目标仍 registered。该回收行为未显示持续堆积。结束附近进程 WorkingSet 28.4 MiB、PrivateBytes 60.4 MiB。单次样本不能代替长时间 RSS/PrivateBytes 趋势。


只读账号的 Go Standard/race 定向回归与桌面/移动 Chromium 验证通过。18 个 v0.8.9-dev Standard/Lite-Web/Lite 归档已按包含此功能的最终源码重建并审计。Windows Standard 现场于 2026-12-28 02:30 UTC 更新至该归档中的二进制。其 SHA-256 为 39f862e6a481db49e8387b978a9670e2bd1f59f77f52e46928b554ba0612aa38。计划任务 Enabled/Running 且含 Boot trigger，Web 监听 0.0.0.0:18080，登录文件未改。启动门禁确认 H.264 4K 输入帧增长和 platform-119 registered。02:38 UTC 再次只读复核显示 source 无丢包且帧持续增长，目标 registered，会话数 0。该现场未配置第二个只读登录文件，只读账号的真实浏览器证据来自本机 Chromium fake-config smoke。

2026-12-28 02:30 UTC，Windows 现场部署了包含只读功能的最终 v0.8.9-dev Standard 二进制。传输前候选版本与完整 SHA 已核验，旧版另存回滚副本。计划任务启动、LAN Web、安全认证、H.264 输入帧增长、0 丢包和 target-119 注册全部通过部署门禁。02:38 UTC 再次检查显示持续 streaming，活动 GB 会话 0。


2026-12-28 最终归档为只读工作台功能完成后重建版本，Standard/Lite-Web/Lite 共 18 个包位于 `/tmp/streambridge-packages-20261228-readonly-final`。该目录 SHA256SUMS 全部通过，scripts/audit-packages.py 的归档结构、SBOM 引用和秘密特征扫描通过。Windows Standard 现场当前 exe SHA-256 为 39f862e6a481db49e8387b978a9670e2bd1f59f77f52e46928b554ba0612aa38，与归档候选一致。


## 2026-12-28 Windows 既有版资源基线与本机工作台

Windows Standard v0.8.9-dev 在 05:18–05:58 UTC 记录同一 PID 共 41 个分钟样本。下表为首值、观测峰值和末值，分钟采样可能漏掉短峰。

| 项目 | 首 | 峰 | 末 |
| --- | ---: | ---: | ---: |
| 工作集 MiB | 30.645 | 34.730 | 31.453 |
| 私有内存 MiB | 61.887 | 65.957 | 62.652 |
| Go 堆 MiB | 7.629 | 10.424 | 6.761 |
| 句柄 | 280 | 285 | 280 |
| 套接字 | 5 | 7 | 5 |
| 协程 | 18 | 24 | 18 |

线程 20，运行时内存 25.496 MiB，GC 次数 12275 → 14537，累计暂停 763.029 → 910.375 ms。FFmpeg 单进程峰值工作集 470.461 MiB、私有内存 1106.402 MiB，末次已退出。网关句柄与协程回落，未复现用户报告的 51.9 MiB 持续增长。输入帧 251740 → 311718，丢包与重连均为零，点播计数 34 → 42，队列溢出 475 → 572，活动样本中最长间隔 5837 ms。该时段有输出积压，仍须对照新版编码分支和实际解码。

Linux amd64 i7-10700K，GOMAXPROCS=4，BenchmarkResourceStatus 在 250 ms 窗口测得刷新 175560 ns/op、3371 B/op、30 allocs/op，缓存 45.26 ns/op、0 allocs/op。仅测网关采样，不含子进程、JSON 和浏览器。editor-smoke 在桌面和手机 Chromium 以模拟状态验证队列详情、刷新保持历史偏移与焦点、只读权限和资源显示，并检查 320 px 无页面横向溢出。


本轮启用 STREAMBRIDGE_TEST_PLAYBACK=1 执行 TestDecodedPlayback，模拟 H.264 1280×960、25 fps、GOP 50 和 G.711 A-law。8 次 UDP/TCP 中途点播含 40–1001 ms ACK 延迟，480 帧解码比对匹配，停帧 0/8，ACK 到 IDR 最长 1.881 s，起播后最大到帧间隔 40.714 ms。TCP 背压、音视频丢包、重排与按需回收定向 race 连跑 5 轮通过。Lite、Lite-Web 全包 race 各通过一次。此处均为本机结果。


监控接入后 Standard 全包、Standard race、go vet 和 git diff --check 通过。Chromium 复测资源曲线、锁定清空以及刷新焦点。启用 STREAMBRIDGE_DIRECTOR_BROWSER=1 运行 TestDirectorBrowserAgainstLiveGateway，本机模拟 RTSP 输入、网关、FFmpeg、RTSP 接收和 Chromium MJPEG 预览验证编码 PID 和输入输出计数、变化画面、遮罩、图层应用、恢复与数字巡航。RTSP 收到 122 个访问单元，其中 121 份不同载荷，最大间隔 1.805 s。此值包含多次场景重配，持续播放的停顿优化仍需跟踪。

## v0.9.8-dev 图层缩放对照

Linux 单逻辑核 2，FFmpeg 解码、滤镜与编码各 1 线程。固定输入 testsrc2 3840×2160、25 fps、4 秒、libx264 ultrafast、GOP 25。比较 fast_bilinear 缩到 1280×720 在 hqdn3d、unsharp+eq、drawtext 之前或之后，输出 libx264 ultrafast zerolatency、GOP 25 到 null，按后、前、后、前顺序交替，均完成 100 帧。

| 缩放时机 | 两轮墙钟时间（秒） | 两轮用户态 + 内核态 CPU（秒） | FFmpeg 最大 RSS（KiB） |
|---|---|---|---|
| 图层末尾 | 14.065 / 13.484 | 14.065 / 13.484 | 170160 / 170276 |
| 降噪之前 | 2.589 / 2.542 | 2.589 / 2.542 | 114192 / 116816 |

这是离线处理吞吐。两种顺序会改变细节及文字相对大小。TestLayerVisuals/resize、resize-mask 验证实际 H.264 解码像素、时间戳、右下锚点与禁用，TestResizeBounds 防止上采样和遮罩越界，TestDetectionSizeAfterResize 覆盖旋转后的坐标。视觉组 26 项通过、零跳过。Chrome 桌面和手机覆盖 13 个预设、17 种图层、缩放后裁剪定位，导演向导添加与撤销。工作流 smoke 等待真实 set_variable 记录刷新，避免成功提示与异步 GET 的竞态。

Standard 与 race 各 25 包，Lite 和 Lite-Web race 各 20 包，vet 通过。18 份归档校验和、SBOM 和文件审计通过。Windows Standard 已在无会话且编码器空闲时更新，SHA-256 b764e360d742f2c96e35ebc839c478d9568709edb225081644471c1734fb8251，回滚副本存在。任务含 Boot 触发、启用且 Running，监听全部 IPv4，匿名 401，登录后来源 25 fps，GB 119 注册成功。未修改现场滤镜参数。

现场 HTTP LAN Chrome 兼容预览 960×540，桌面两轮各 122/104 帧、相邻变化 121/103 次，首帧 1153/1040 ms，最大间隔 1055/711 ms，第二轮 4 次超过 400 ms，最长发生于第 38 帧后。390 px 视口两轮均 122 帧、121 次变化，首帧 1171/1097 ms，最长间隔 268/359 ms。请求均已关闭，进程运行 128 秒时输入 3199 帧，FFmpeg 0，RSS 27.32 MiB、堆 5.18 MiB、271 handles。桌面停顿成因、长期资源趋势和 GB 平台接收端仍待验证。

## 兼容预览长间隔定位

MJPEG 每个分片从第二帧开始附加 X-Frame-Gap-Ms 和 X-Previous-Write-Ms。前者为网关开始转发两帧的间隔，后者含前一帧从 FFmpeg 管道读数据、写 HTTP 和 Flush。浏览器按最长绘制间隔保留对应的收齐 JPEG 间隔及解码、绘制和取样耗时。收帧间隔含浏览器调度，不能直接当作网络延迟。各项有重叠，不能相加。首帧和主动暂停期间跳过的帧不进入比较。

本机 editor race 177 个测试通过，Chrome 桌面、手机和只读账号通过。BenchmarkPreviewMJPEG 在 i7-10700K 上转发 32 个 64 KiB 分片，1.321 ms/op、85103 B/op、1127 allocs/op。仅活动兼容预览增加两个计时值和分片头，浏览器只保存一组最长间隔记录。现场 v0.9.8-dev 尚未包含这次增量。

## v0.9.9-dev 现场复测

Standard、race 各 25 包，Lite 与 Lite-Web race 各 20 包，vet、Chrome 编辑器、导演、数字视角、变量、工作流、MQTT 与本机 Gateway 集成通过。固定原画期间无分片到达时，恢复后的首帧重新建立基线。18 份归档校验和、SBOM 和文件审计通过。Windows Standard 在无点播、无 FFmpeg 时替换，SHA-256 da3395cf31b5c803c3085594dbc235a35460fa4985ae86caf78bac17aa3f99ed，备份存在，自启动任务启用且运行，监听全部 IPv4，匿名 401，输入 25 fps、GB 119 已注册。

现场 LAN HTTP Chrome 960×540，两轮各使用桌面和窄屏视口。除帧数外单位均为 ms，分段耗时取最长间隔对应帧。

| 视口 | 首帧 | 帧数 / 相邻变化 | 最长间隔 | 网关间隔 | 前帧写出 | 收帧间隔 | 解码绘制 |
|---|---:|---:|---:|---:|---:|---:|---:|
| 1366 | 2345 | 123 / 122 | 315 | 315 | 0 | 315 | 3 |
| 390 | 1069 | 122 / 121 | 304 | 303 | 0 | 304 | 3 |
| 1366 | 1370 | 125 / 124 | 313 | 313 | 0 | 313 | 3 |
| 390 | 724 | 121 / 120 | 368 | 370 | 0 | 369 | 3 |

四段无超过 400 ms 的绘制间隔，0 ms 表示不足 1 ms。当前最长间隔在网关转发起点已出现，需继续分辨输入、关键帧和解码管道。历史超秒停顿未复现。关闭后运行 86 秒时输入 2148 帧，FFmpeg 0，RSS 26.92 MiB，堆 3.36 MiB，251 handles。以上为工作台预览，平台播放器仍待验。

## MJPEG 直播解码管道

TestPreviewPipeTiming 使用单调时钟模拟 1 MiB 关键帧写入，130 ms 采样时仍在写，150 ms 完成。随后验证跨窗口写入峰值、普通帧、340 ms 无新增输入和窗口清零。editor race 178 项通过。Chrome 桌面、手机、只读账号 smoke 通过，模拟分片检查管道指标、长间隔和恢复。该增量尚待现场验证。

## 资源趋势窗口本机复测

scripts/editor-smoke.cjs 在 10 分钟前插入独立峰值，验证 15 分钟可见、5 分钟排除、导出范围一致、CPU 变化 +3.0、切换时复用同一画布、窄屏无横向溢出和锁定后清空。桌面、移动、只读均通过。图表仅使用当前标签页原有的有界数值样本，切换时间范围无需请求网关。服务器内存与浏览器画布分开计量。

## 运行状态与拓扑的分页定位

2027-01-02，运行 `node scripts/editor-smoke.cjs "$gateway" --loopback-only --monitor-only`。本机 Standard 工作台在 1366×900、390×844、320×844 三种视口登录后载入 256 个合成来源和 512 个 GB 目标。覆盖分页、筛选、设备 ID 和中文搜索、告警定位、点播修订冲突、Webhook 列表重排，以及虚拟通道和三种发布协议跳转。检查无额外媒体请求和水平溢出。

在 Chromium 上直接替换包含焦点的来源列表，刷新时可能把页面滚动位置限制到删除一部分节点时的高度。320 px 下复现目标卡片顶部从 115 px 跳到 2679 px。现在先在完整列表中释放旧焦点，重绘后按身份恢复焦点。三种视口各连续刷新三次，检查标题在吸顶栏和视口下沿之间、命中可见元素、位置变化小于 1 CSS px。

同日增补 `scripts/monitor-smoke.cjs`，用 Playwright 拦截静态资源和 API，直接加载工作区的 Web 文件与合成状态。Chrome 138 和 Chromium 159 各通过上述三个视口，Chromium 另测 320×568。此轮仅验证工作台，实际注册、换绑和平台解码另验。

- 同一来源有三个同名目标，其中两个有相同的 53 字符目标 ID。Ctrl+K 搜索 GB28181、通道名和通道 ID，分别用键盘和触控打开第二、第三个目标并核对设备 ID。
- 从告警定位第三个目标，连续三次倒序刷新后焦点和设备一致，行顶变化小于 1 CSS px。手动回到页首后再刷新，滚动位置保持在页首。重复目标和设备组合时回到来源。
- 两条相同时间和路由的记录按本机点播编号区分。选中点播 7，切换等待关键帧、当前分支首帧和连续写出阶段，累计视频帧数始终大于 1。检查展开与焦点保持，并核对通道标识冲突和 INVITE 报文过大的中文提示。全程未请求预览或点播管理接口。

同机 Chromium 1366×900 的单页刷新对照使用相同数量的合成来源和目标，附带队列、历史和编解码参数。调用 `showStatus` 或 `showTopology` 后读取 `#live.offsetHeight`，每组七次，取首轮之后六次的中位数。运行状态从 301.45 ms 降至 15.95 ms，列表区域元素从 26,989 降至 1,154。拓扑从 69.2 ms 降至 4.2 ms，元素从 4,101 降至 183。计时含页面布局，服务端采集、网络传输和平台解码另验。

## 工作台监控、品牌和导航

2026-12-29，使用 Chrome 138 执行 `scripts/editor-smoke.cjs`。1366×900 和 390×844 检查运行状态、拓扑、资源采样、品牌预览和实际登录页，以 320×568 检查窄屏只读导航。使用 `STREAMBRIDGE_SCREENSHOT_DIR` 保存浏览器截图。

断言覆盖抽屉顶部跟随工具栏、聚焦当前页、Esc 回焦、从工具栏进入品牌页、只读隐藏编辑入口、两个 Logo 的独立上传和预览、深色主题品牌按钮配色、请求期间禁用和清空登录码、401 错误和重新认证。拓扑覆盖暂无输出、同源拼接路由去重、配置跳转及轮询后保留焦点。资源页覆盖图表范围、历史光标、基线和脱敏导出。素材库另以合成视频验证持续变化、复用和 Logo 跳转。

拓扑和资源使用本机合成状态。品牌样例复用已解码的工作台 Logo，抽屉只在打开时观察工具栏尺寸。浏览器样例与本机构建结果待发布后现场核对。

## 流拓扑与虚拟通道的链路详情

2027-01-02，用 Standard 独立编辑器登录，Chrome 138 和 Playwright 1.65.2 配套 Chromium 分别执行 `scripts/editor-smoke.cjs <二进制> --loopback-only --monitor-only`。在 1366、390、320 px 注入合成状态，覆盖 256 路分页和同一虚拟通道通过父目录、独立注册、RTSP 三个出口共用一个编码分支。告警与配置跳转按注册身份和设备 ID 定位，活跃来源计数排除单独的注册行。

来源 25.0 fps、虚拟通道 8.0 fps、两个同名点播分别写出 8.0/0.0 fps，移除写出采样时显示「暂无采样」。核对切换、列表倒序、队列展开、焦点、点播编号复用、来源移除、点播诊断跳转及窄屏操作区。另在完整编辑器回归验证只读账号无编辑控件。详情沿用 5 秒状态刷新，测试期间无预览或点播管理请求。

`TestGBTopologyBrowserAgainstLiveGateway` 用同一台模拟摄像机、两个本机 GB UDP 接收端和 Chromium 验证实际点播。来源每秒 10 张，一次编码每秒产出 5 张，共享目录和独立注册分别写出 5 张。主通道空闲。两个接收端逐帧解码、对照同时间戳的 PS 内容，第一路 BYE 后另一路继续接收。[命令、实测时序与归属规则](gb-topology-live.md)

## 来源、编码与 GB 写出同窗诊断

2027-01-01，Go 1.27.5 本机 Standard、Standard race、Lite、Lite-Web 各通过 22 项定向回归。状态采样复用网关的 1 秒监控定时器，仅在提供 Web 时启用。认证状态 API 保留最近一对采样形成的窗口，诊断历史和脱敏导出省略此字段。连接、编码器启动及 GB 媒体路由发生变化时，跨代计数不作差。测试另覆盖源排序变化、64 条点播历史回卷及退出后清除。

| 定向测试 | 本机证据 |
|---|---|
| `TestMediaWindowBlockedPeerAndDecodedRecovery` | 同路合成 H.264 320×240、25 fps 由同一个 PS 封装器发给两个 GB TCP 测试接收端。首个 400 ms 窗口输入和快端各 10 帧，慢端完整写出 0 帧、丢弃 8 帧。快端持续解码 66 帧，慢端由从零计数的第 50 帧 IDR 恢复，连续解码 16 帧。两路像素哈希逐帧与参考一致，最长写出间隔分别为 40 和 1600 ms。关闭后两路订阅与写入协程均回收。 |
| `TestMediaWindowInflightWriteAfterRebind` | 同一 SIP 会话换绑后，已开始的旧分支 TCP 写入于 160 ms 完成，会话累计完整写出、慢写各增 1，新分支窗口两项实测为 0。新分支首个关键帧随后写出，RTP 序号连续。 |
| `scripts/editor-smoke.cjs` | Chrome 138 以 1366×900、390×844 验证合成状态。1.250 秒窗口同时展示来源 25.6 fps、编码产出 20.0 fps、慢端实测 0.0 fps、快端 20.0 fps。缺测与零值分开，旧分支写入有提示，刷新保留展开状态与键盘焦点，拓扑复用同一窗口。桌面三列、手机纵排，无水平溢出。320×568 只读导航也通过。 |

点播面板只计网关完整交给传输层的视频帧。上述解码来自测试接收端，工作台浏览器用例使用合成状态。本次增量待发行包、Windows 部署、真实 GB 平台解码及浏览器长时间连续播放核验。

## v0.9.10-dev Windows 现场及局域网预览

2026-12-28 20:38 UTC。更新前 v0.9.9-dev 的两路历史 TCP 点播均已由对端关闭，首帧 667 / 2671 ms，视频 245 / 235 帧，最大写帧间隔 156 / 154 ms，无队列溢出。后一次共享编码启动的关键帧等待、启动进程和首帧处理分别为 1993、6、632 ms。以上为发送侧数据。

复核六平台三版本 18 包 SHA256SUMS。会话和 FFmpeg 均归零后备份替换，Standard 现场程序 SHA-256 为 5c383d0480680a5f8f5d8f0cd000a3a5dd47434a03612010201c72940e96f721。任务 Enabled、Running、有开机触发器，监听全部 IPv4 网卡，匿名访问受保护接口 401。运行 14 至 61 秒，输入帧从 349 增至 1524，目标 registered，丢包计数为零。

| Chrome HTTP 视口宽度 | 预览分辨率 | 首帧 ms | 帧数 / 内容变化次数 | 最大绘制间隔 ms | 对应网关间隔 / 浏览器收帧间隔 / 解码绘制 ms | 窗口内最大送帧间隔 / 写管道 ms |
| --- | --- | ---: | ---: | ---: | --- | --- |
| 1366 | 960×540 | 1044 | 123 / 122 | 328 | 320 / 328 / 3 | 156 / 2 |
| 390 | 960×540 | 1070 | 122 / 121 | 333 | 323 / 333 / 3 | 151 / 0 |

两次预览均已关闭，无页面错误或水平溢出。网关 RSS 在启动后、预览中、关闭后分别采到 21.30、26.80、25.83 MiB，Go 堆 3.32、7.13、4.18 MiB，句柄 199、249、245，FFmpeg 0、1、0。短时采样尚无法判断长期增长。JPEG 窗口可能覆盖多个压缩帧，不能据此推断某一关键帧的独立解码耗时。平台播放器与音画同步另验。

## v0.9.11-dev 历史 PS 与预览进程

Linux amd64，i7-10700K，GOMAXPROCS=2。go test -run '^$' -bench '^BenchmarkPSReplayWrite$' -benchtime=500ms -benchmem -count=3 ./internal/media，128 KiB 合成 H.264 关键帧写入 io.Discard。独立载荷 12526–13103 ns/op，139504 B/op，3 allocs/op。池化同步写入 4236–4325 ns/op，0–1 B/op，0 allocs/op。此项只测 PS 写入，完整下载仍持有最终响应。TestSourceHistoryPSIsKeyframeAlignedAndBounded 覆盖精确上限、超出一个字节时拒绝整份响应。

TestPreviewDecoderAccounting 验证双进程合计、部分缺测和退出。editor-smoke.cjs 通过模拟状态核对 19 张趋势图、独立解码器数据及导出。TestDirectorBrowserAgainstLiveGateway 本机 Chrome + FFmpeg + 合成 H.264 RTSP，确认实际解码器工作集可采、退出计数归零。管理员和限定账号分别绘制 80 / 48 帧，最长间隔 1504 / 1206 ms，两个预览请求关闭。含遮罩、数字放大、场景切换和恢复，RTSP 输出 189 个 AU、184 个不同载荷，最长间隔 1.504 s。切换时尚有可感知停顿，未验证现场接收端。

### Windows Standard v0.9.11-dev 现场复核

2026-12-28 21:08 UTC，网络恢复后确认旧版 v0.9.10-dev 同一 PID 已运行 1806 秒，输入 45152 帧，工作集 27.08 MiB、堆 3.98 MiB、248 个句柄。此前一次实际点播的共享编码器样本为 CPU 189.5%、RSS 471.09 MiB，输入 24.9 fps、输出 10.4 fps，延迟 633 ms。仅为旧版单次采样。会话结束后 FFmpeg 归零，复核空闲后备份替换。

Standard 与 race 各 25 包，Lite 和 Lite-Web race 各 20 包，vet、18 包文件审计、版本、SBOM、校验和通过。现场程序 SHA-256 f277a2200ea75b056786904c9678989101da7b07fc2293a44baff47286fb6c85，备份存在，开机触发已启用、任务运行，监听全部 IPv4 网卡，匿名受保护请求 401，目标注册正常。运行 16 至 62 秒，输入 397 至 1547 帧。Chrome HTTP 960×540 预览，1366 / 390 px 视口首帧 420 / 1055 ms，122 / 121 帧，121 / 120 次内容变化，最大绘制间隔 234 / 329 ms，无页面错误或水平溢出。预览期间工作集 27.08 MiB，独立解码器 CPU 72.5%、RSS 69.32 MiB。关闭后两个请求均结束，现场进程与 API 解码器计数均为零，网关工作集 27.19 MiB。该窗口无 GB 点播，接收端仍待验证。
