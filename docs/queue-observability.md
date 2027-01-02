# 背压、慢目标与点播回收

## 读状态

同一来源的 `sources[].ps_queue` 统计原画 PS 订阅，`sources[].au_queue` 统计原始编码访问单元的订阅，包括滤镜输入、RTSP、录像和预览。各 GB 点播的 `playbacks[].queue` 跟踪当前实际订阅的 PS 队列，可覆盖原画和处理分支。源级计数无法单独指出哪个滤镜或预览最慢。队列对象的值全零时，JSON 整体省略该对象。已有的源级 `overflows`、点播 `queued_frames` 和 `queue_peak_frames` 继续提供。

排查停帧时，取同一来源和同一次点播的连续样本，按下表检查增量。切换输入后，点播深度只计新队列、峰值取各段最大值、损失计数累加。结束后深度归零，最近 64 次点播保留数值，释放所有订阅引用。

| 字段 | 口径与定位 |
| --- | --- |
| `queued_frames` | 当前等待的帧，排除已取走并正在写网络的帧。源分支汇总各订阅，因此可高于单队列峰值。TCP 等待 ACK 时只预留名额，深度为零。 |
| `peak_frames`、`peak_bytes` | 单个队列的历史高水位，字节峰值含额外保留的随机访问帧。生产端取发送前深度与字节数加此次入队量，消费者并行读取或直接接收时，这是保守上界。字节数按 PS 有效载荷或 AU 含 Annex B 起始码的长度计算。 |
| `overflows` | 本队列的三种预算超限次数之和。一次触发可丢弃多帧。多个订阅同时溢出时，分支按受影响的订阅分别计数。 |
| `frame_overflows`、`age_overflows`、`byte_overflows` | 同一次发布先判满帧，再判最早一帧的截止时间，最后判字节预算，最多命中一种。空队列也会拒绝超预算的普通预测帧。 |
| `oversized_units` | 超硬上限被拒绝的输入，分支按单元计，活跃订阅分别记一次。AU 硬上限为 8 MiB，已封装 PS 允许另加 64 KiB 头部开销。RTSP 解包时直接拒绝的 AU 仅进入源级 `oversized_access_units`。源级 `oversized_frames` 统计达到队列字节预算的帧，包含成功入队的大关键帧。 |
| `expired_frames` | 帧已被消费者取出，因队龄超限被丢弃。即使生产端已停止，TCP 写阻塞或协议握手结束后也可能发生。 |
| `dropped_frames`、`dropped_video` | 被清队、超预算拒绝、硬上限或消费过期实际丢弃的副本数及其中视频副本数。各订阅计数相加，不代表源丢包数。无编码类型的 PS 保守按视频计。切换模板主动清队、关闭订阅以及等待关键帧时跳过的预测帧均另行处理。 |
| `recovery_events` | 每次丢弃涉及视频或已有视频恢复标记时加一。普通 G.711 单包过期不要求视频恢复。一个恢复周期可含多次丢弃，实际进入恢复等待的次数见点播 `recoveries`。 |

源级旧字段 `overflows` 还包括超硬上限视频引起的逐订阅恢复。原画和滤镜输入从采集时间计算队龄。滤镜输出和临时处理预览从处理结果发布时开始计算新队列预算，保留原始采集时间。编码延迟需要结合源画面与处理结果的时间对照。TCP 慢端另看 `tcp_write_ms`、`max_tcp_write_ms`、`tcp_slow_writes` 和 `max_video_gap_ms`。单次发送成功只确认网关完成写入，播放器需独立测量像素变化和呈现间隔。

Prometheus 增加带 `branch="ps"` 或 `branch="au"` 的 `streambridge_branch_queued_frames`、`streambridge_branch_queue_peak_frames`、`streambridge_branch_queue_peak_bytes` 和 `streambridge_branch_queue_<计数名>_total`。三类溢出各自导出。未产生观测的分支不建立时间序列，每个使用过的来源分支至多 11 条。指标标签不含逐次点播标识。

## 开销与生命周期

- 采集直接复用生产端已有互斥锁和分支字节偏移环，峰值只在刷新时写入。每个订阅维护一份标量状态及可分离的引用，正常逐帧路径没有额外的定时器、协程或按帧分配。消费过期时额外加锁登记损失。
- 最后一个订阅退出时，释放该分支的订阅表和队龄环，保留标量累计值。停止后的 `QueueMonitor` 无法访问媒体、通道或 fanout。源级深度在读取状态时遍历各自订阅，单个点播只读取自身计数。统计期间没有网络写入。
- 原画及处理输出继续使用独立队列，默认每个订阅 64 帧、2048 KiB、500 ms，另允许一个达到预算的随机访问帧。视频发生缺口后等待下一可解码随机访问帧，纯音频缺口继续视频。线程调度或编解码长期落后时，队列丢弃只能限制延迟和内存，恢复出帧仍依赖输入关键帧及可用算力。

## 本机回归证据

2026-12-28，Linux amd64、Go 1.27.5、Intel Core i7-10700K。只使用本机回环、模拟 RTP/RTSP/SIP、内存管道及固定数据。

~~~sh
go test -count=1 ./internal/{media,source,gb28181,status,recording,rtspout}
go test -race -count=1 ./internal/{media,source,gb28181,status,recording,rtspout}
go vet ./internal/{media,source,gb28181,status,recording,rtspout}
go test -race -count=1 -tags=lite ./internal/{media,source,gb28181,status}
go test -race -count=1 -tags=liteweb ./internal/{media,source,gb28181,status}
go test -race -count=10 -run 'Queue|TestSnapshotJSON|TestOutputSessionTCP|TestRecorderExpired' ./internal/{media,source,gb28181,status,recording}
go test -run '^$' -bench 'Benchmark(FanoutPublish100Targets|BoundedAccessUnitFanout|ProgramMuxerBoundedFanout)$' -benchmem -cpu 1 -count=3 ./internal/media
go test -count=1 -timeout 34m -run '^TestRepeatedPlayback$' -v ./internal/gb28181 -args -playback-soak 30m
~~~

Standard 和 race 各 214 项，Lite 与 Lite-Web race 各 198 项，定向 10 轮共 230 项通过。相关包的 vet 及工作区 diff 空白检查通过。

| 测试 | 判定 |
| --- | --- |
| TestQueueStatsBranchLimitsAndRetirement、TestQueueStatsAccessUnitRejectionsAndDirectReaders、TestQueueMonitorConcurrentStop | 大关键帧与后续帧峰值、预算与硬上限分离、AU/PS 隔离、并发释放、主动清队、停止后保留标量 |
| TestSourceSnapshotQueueBranches、TestSnapshotJSON、TestMetricsExposeActiveQueueBranches | 空闲状态兼容、活动 JSON 字段、RTSP 前置拒绝计数和按分支指标 |
| TestOutputSessionTCPBackpressure、TestOutputSessionTCPStaleQueue、TestOutputSessionTCPWriteTimeout | 两订阅并发，慢端满两帧后丢两张视频，快端未丢帧。慢端读恢复后从关键帧继续并校验完整 PS/RTP。100 ms 队龄下模拟阻塞 150 ms，消费端过期 1 帧，生产端溢出 0 次。5 秒写超时回收并可再点播。 |
| TestPlaybackQueueFollowsReplacementAcrossACKAndClose | 待 ACK 换路无积压。两段已激活队列累计溢出 2 次、丢视频 5 帧，合并峰值 3 帧和 16 字节，重复查询计数稳定。 |
| TestRecorderExpiredAudioKeepsPredictiveVideo、TestQueueStatsAgeAndConsumerExpiry | 过期 G.711 不触发视频重置，录像继续保留下一预测帧，视频过期保留恢复边界。 |
| TestQueueDeadlineForProcessedMedia | 同一采集时间在原画和处理输出分支使用独立预算，分别核对视频、音频和 PS。 |

### 单路 RTSP、两个 GB TCP 接收端与大帧回收

2027-01-02 在 Linux amd64、i7-10700K、Go 1.27.5 上用两个逻辑核串行运行。测试使用进程内 gortsplib 摄像机、一条真实回环 RTSP/TCP 连接、同一个 SIP 管理器、两个回环 UDP 注册器和两条主动 TCP/RTP/PS 连接。H.264 Main 配 G.711 A-law，H.265 Main 配 G.711 μ-law，视频均为 8 位、两个闭合 GOP，允许两个 B 帧并检查实际 PTS 重排。FFmpeg 只生成测试信号和离线解码收包结果。需安装带 libx264、libx265 和 testsrc2 的 FFmpeg 及 ffprobe，并核对四个子项都执行。

~~~sh
go test -race -count=3 -run '^Test(VideoTrack.*|RTSPBurstDualGBPlayback)$' ./internal/source ./internal/gb28181
STREAMBRIDGE_TEST_PLAYBACK=1 GOMAXPROCS=2 go test -p 1 -count=1 -timeout=2m -v -run '^TestRTSPBurstDualGBPlayback$' ./internal/gb28181 -args -tcp-playback-peers=2
go test -run '^$' -bench '^BenchmarkVideoTrackFragments$' -benchmem -benchtime=500ms -count=3 -cpu=1 ./internal/source
~~~

- 常规测试用 320×240 加速生成突发。设环境变量后按实际时钟发 3840×2160、25 fps、GOP 25 的两秒视频。两个 IDR 各追加 896、1536 KiB 合法填充 NALU。比特率按 Annex B 字节和媒体时间计算，峰值取 200 ms 滑窗，排除 G.711 及网络开销。
- 每个网关订阅限制 16 帧、512 KiB、500 ms，允许一个超出字节预算的随机访问帧。第二端请求 128 KiB 接收缓冲，对应发送端请求 32 KiB，首帧开始后暂停读到快端收满 10 帧。慢端必须完整收完在途 IDR，丢弃受损预测链，第二个 IDR 起两个接收端的 PS 逐字节相同。测试用摄像机的发送队列另设为 8192 个 RTP 包，足以注入约 5800 个分片的单帧。
- 低码率组为 320×180、5 fps、GOP 40 的 16 秒视频。第二端等首个 IDR 到达快端后才 ACK。下一 GOP 前注入 8 MiB + 1 字节的分片 NALU，再送同时间戳的完整 IDR 和下一时间戳的预测帧。网关必须仅计 1 次来源超限，隔离同时间戳尾包，直到新的独立画面才恢复。第二端等待约 8 秒是该样本的关键帧间隔。
- 核验同一次 PLAY、每条连接连续 SSRC 和序号、90 kHz RTP 时间、每个 AU 第一个 PES 的 PTS/DTS、DTS 严格递增且不晚于 PTS、20 ms G.711 间隔和原始音频载荷。两端断开前均检查 BYE，随后核验 TCP EOF、两个注销、会话退出及队列清空。快端全程和第二端恢复后的完整 GOP 分别从零启动解码器，逐帧核对原始信号哈希、相邻内容变化及显示时间。FFmpeg 对短 4K PS 曾估成 305/12 fps，ffprobe 显示相邻 49 个间隔实际都是 3600 ticks。测试使用 `-copyts`、只归零起点的 `setpts=PTS-STARTPTS` 和 90 kHz 输出时基。网络间隔以完整视频 RTP 标记到达测试接收端的时间计，独立于离线解码耗时。

#### 实际节奏回环结果

| FFmpeg | 输入 | 自然 / 含填充 / 200 ms 峰值，Mbit/s | 最大 AU，字节 | 快端首帧 / 最长间隔，ms | 第二端首帧 / 最长间隔，ms |
| --- | --- | --- | ---: | --- | --- |
| 4.4.2 | 4K AVC | 46.541 / 56.503 / 114.671 | 1,898,244 | 6.01 / 64.73 | 374.57 / 659.93 |
| 4.4.2 | 4K HEVC | 72.692 / 82.653 / 142.843 | 2,071,942 | 7.09 / 55.19 | 376.88 / 647.78 |
| 4.4.2 | 5 fps AVC | 0.095 / 0.095 / 0.219 | 5,470 | 0.19 / 201.18 | 8000.94 / 201.03 |
| 4.4.2 | 5 fps HEVC | 0.128 / 0.128 / 0.412 | 10,297 | 0.21 / 201.17 | 8000.72 / 200.68 |
| 8.0.1 | 4K AVC | 46.626 / 56.587 / 114.807 | 1,898,993 | 6.06 / 64.65 | 367.08 / 650.91 |
| 8.0.1 | 4K HEVC | 72.987 / 82.948 / 142.952 | 2,068,627 | 6.98 / 85.25 | 373.21 / 681.40 |
| 8.0.1 | 5 fps AVC | 0.095 / 0.095 / 0.219 | 5,464 | 0.17 / 210.95 | 8012.40 / 201.82 |
| 8.0.1 | 5 fps HEVC | 0.128 / 0.128 / 0.413 | 10,315 | 0.19 / 218.77 | 8019.95 / 200.76 |

首帧从首个摄像机视频单元开始发送算起。两版共 8 组，逐帧实解 780 张，核对 5400 个音频包，快端丢弃 0。4K 每组快端完整 50 帧，第二端在途 IDR 与快端相同，另从下个 IDR 独立解码 25 帧。慢端单次写阻塞 363–373 ms，队列清掉 26 个单元，含 8 个视频单元。恢复前跳过的后续预测帧另计。5 fps 每组快端 80 帧，第二端恢复后 40 帧。首个音频包相对同起点视频的最大偏移为 348 ticks（3.87 ms），后续音频每包固定前进 1800 ticks。测试仅验证两种音频原始载荷和时序。

进程中同时保有测试素材、回环收发端和用于逐帧比对的两份收包数据。两轮均在 4K 阻塞时从 6 文件描述符、2 协程升到 18、27，逐组退出后回到 6、2。4.4.2 和 8.0.1 对应的 Go 测试进程 RSS 采样最高 157856 / 150844 KiB，末点 34316 / 47472 KiB，末点 runtime Sys 为 189810 / 193906 KiB。两次强制 GC 后活堆从素材生成前约 0.45 MiB 到首轮 4K 结束约 1.50 MiB、四组结束约 1.55 MiB。采样不含外部 FFmpeg。这些数值包含测试夹具，独立网关长期常驻、物理网络拥塞、严格依赖 PS 声明速率的接收端及平台浏览器仍待实测。

#### 解包时的超限、分片内存和 B 帧时钟

- gortsplib 5.7.1 可在网关分片累计上限（8 MiB 加 RTP 封装余量 64 KiB）之前拒绝一个超大的 NALU 或合计超限的多个 NALU。库没有导出这两个错误的类型，当前仅识别对应的两个错误前缀。更新依赖时需跑 `TestVideoTrackFragmentedRTPBudget`，覆盖两种编码、含起始码正好 8 MiB、超过一个字节、单 NALU 和多 NALU 超限。同一时间戳的尾包不会启动新解码链。
- 解包器拼完大帧后内部切片长度变为零，底层仍能引用所有分片。进入或退出超过 512 KiB 的 RTP 负载区间时，在已确认的 AU 边界更换解包器。连续大帧复用，切换保留 SPS/PPS/VPS 和 DTS 提取器。解包出错、分片中断或超限时立即释放解包器，待随机访问帧恢复。
- RTP 结束标志缺失时，每路只暂存一个可能结束 NAL 的尾包，复用只读负载。下个视频包时间戳变化时，在私有包头补 Marker，再交给原解包器。正常带 Marker 和 FU 中间包直接解包。若整个流没有 Marker，末帧仍须等下一时间戳确认，断流则随拉流超时回收。未结束的 FU 遇到新时间戳或新的 NAL 起点时丢弃，避免拼接损坏画面。见 `TestVideoTrackLargeBufferedAUSurvivesMissingMarker`、`TestRTSPMissingMarkerAndInterruptedVideoFragment`、`TestVideoTrackInvalidFragmentReleasesDecoder` 和 `TestVideoTrackMissingMarkerKeepsRTPReadOnly`。
- Linux amd64、Go 1.27.5，独立解包测试逐组保留同一条轨道。首个 4000 字节分片帧缺 Marker，接着送含起始码正好 8 MiB 的合法 AU，再送 30 个 4000 字节分片帧。每点释放返回值并强制两轮 GC。修复前均交付 31/32 帧，H.264 活堆为 394 → 16946 → 8762 KiB，H.265 为 400 → 16960 → 8776 KiB。修复后均交付 32/32 帧，PTS 与内容编号一致，活堆分别为 393 → 393 → 397 和 394 → 394 → 398 KiB。若大帧自身没有 Marker，确认边界前仍持有约 8 MiB 分片，30 帧后回落到 397 / 399 KiB。全程无 Marker 时 31/32 帧已交付，末帧 PTS 为 115200，活堆 401 / 403 KiB。现场接收端的解码和 RSS 另测。
- 这次边界处理在 amd64 上每个视频输入增加一个 160 字节的结构，并移除原轨道的缓冲标志与 PTS。无需为每个目标开队列、协程或定时器。对照上一版大帧回收，正常 H.264 分片基准单核 500 ms 交替三轮，64 KiB 中位数 13.91 → 14.34 μs，2 MiB 为 439.05 → 440.70 μs，均为 4 allocs/op。单独测补 Marker 和交付两个包为零分配。
- 独立 Go 进程中，将单个 8,388,604 字节 H.264 NALU 经真实 RTP 编解包，释放返回值，保留 track，接着输入 30 个 4000 字节的分片帧，各点强制两轮 GC。基线 `eec4cd8` 的样本活堆为 390 → 8751 → 8755 KiB，调整后为 392 → 392 → 396 KiB。该样本测分片引用滞留，与 RSS、PS 队列或现场整机的内存口径分开。
- 单核连续 H.264 RTP 解包基准，500 ms 三轮交替。64 KiB 调整前中位 13.69 μs，调整后 13.71 μs。2 MiB 调整前中位 426.42 μs，调整后中位 428.60 μs，最慢一轮 600.30 μs。两种尺寸调整前后都是 4 allocs/op。该基准复用输入 RTP，隔离解包过程。大帧高低频繁交替时会额外初始化解包器，极端交替负载仍需单测。
- `TestVideoTrackH264ReorderAfterReset` 使用合成 5 fps 片段的 SPS/PPS 和 IDR、P、B 片头。mediacommon 2.10.1 学习重排时曾给出 0、18000、18090 的 DTS，而最后一帧 PTS 为 18000。若只预留 90 个刻度，B 帧比估算早 1 个刻度便会使相邻两个 DTS 量化成同一个毫秒。现在仅在重排学习开始时，将首个有余量的参考帧 DTS 最多提前 180 个刻度。B 帧 DTS 超过原 PTS 时回到该 PTS，若与上一 DTS 相差不到 90 个刻度则报错并等待随机访问帧。样本 DTS 为 0、17820、18000。稳定期沿用提取器时钟，显示时间和音频时钟保持同步。[主线边界回归](verification.md#双-gb-慢端4k-突发与长-gop)

本轮 `source` 与 `gb28181` 两包 Standard 和 race 各通过 182 个顶层用例。加速模式曾在等待关键帧时短时间推送 440 个音视频单元，订阅协程来不及处理，出现预期外溢出。现仅在加速的低帧率组中按每个视频周期等第二端消费完，保留对丢弃次数的断言。调整后 FFmpeg 4.4.2 定向 race 三轮、8.0.1 五轮、Lite 与 Lite-Web 定向回归均通过。实际节奏测试保持按媒体时钟发包。

两包通过 `go vet`。Windows amd64、Linux ARMv7 的两包测试程序均完成无 CGO 交叉编译，尚待实机运行。

#### 双端独立接收与相机调度

2027-01-02 的追加回归将实速发送移至独立协程，用同一单调起点每 40 ms 调度一组媒体，保留 gortsplib 的实际发送队列。快端读到 10 张及对应音频后允许慢端读完在途 IDR，此后两端并行接收。5 fps 组仍在快端已收到首张后 ACK，第二个 GOP 前启动慢端读超时。不同系统实际接受的 TCP 缓冲大小各异，验收仍要求慢端出现视频丢弃和恢复、快端零丢弃、在途 IDR 字节完全相同、第二个 GOP 的 PS、逐包 PTS 和逐帧解码结果匹配。加速测试继续按接收进度送包。

Linux amd64、Go 1.27.5、FFmpeg 4.4.2、两个逻辑核，在上方实速命令中增加 `-race`，四组通过。表中迟到按发送协程进入本组媒体前的时间与原定时点之差计算，表示测试信号的调度延迟。

| 输入 | 最大发送迟到 ms | 快端首帧 / 最长间隔 ms | 慢端首帧 / 最长间隔 ms | 慢端最长写入 ms | 慢端丢弃单元 / 视频 |
| --- | ---: | --- | --- | ---: | --- |
| 4K AVC | 1.95 | 28.73 / 84.56 | 377.09 / 682.54 | 358 | 26 / 8 |
| 4K HEVC | 1.00 | 34.09 / 95.13 | 387.44 / 694.47 | 365 | 26 / 8 |
| 5 fps AVC | 59.67 | 0.49 / 344.67 | 8145.64 / 201.98 | 0 | 0 / 0 |
| 5 fps HEVC | 22.25 | 0.51 / 299.53 | 8101.89 / 201.91 | 0 | 0 / 0 |

两组低帧率测试均注入超过 8 MiB 的损坏单元，随后等新 IDR。音频初始偏移最大 1305 ticks（14.5 ms）。含测试夹具和 race 运行时的进程采样 RSS 最高 552516 KiB，最后一轮 GC 后存活堆 1632144 字节，文件描述符和协程 6 / 2 → 18 / 29 → 6 / 2。Windows 和 macOS 的实际调度及套接字窗口另验。

同日整合后再用 FFmpeg 4.4.2 和 8.0.1 分别执行一次实速命令。四组 4K 快端各收齐 50 张、100 包 G.711，画面最长间隔 62.39 ms，慢端最长写入 360–367 ms，各丢 26 个单元并在第二个 GOP 恢复，最长间隔 649.32 ms。四组 5 fps 快端最长间隔 259.47 ms，延迟 ACK 端首次完整收帧在 8.019–8.061 秒。所有阶段收尾采样均为 6 个文件描述符和 2 个协程。此次为普通构建的本机合成负载，发送协程最晚调度 6.92 ms。

### 微基准

| 单核基准 | 修改前单次 ns/op | 本轮三次 ns/op |
| --- | ---: | ---: |
| 100 个 PS 订阅 | 6427 | 6901–7568 |
| 双订阅 AU | 279 | 265.7–271.1 |
| PS 双目标 H.264 和 G.711 A-law | 57315 | 55706–56698 |
| PS 双目标 H.265 和 G.711 μ-law | 49314 | 48495–49470 |

以上均报告 0 allocs/op。初始化缓存导致两项 PS 基准首轮均摊 13 和 5 B/op，后两轮均为 0 B/op。100 目标用例中位数 6960 ns/op，比单次历史基线高约 8.3%，包含满队列和调度开销。该结果用于追踪热路径成本，实际多核容量、端到端时延和低配机器功耗仍需分别测试。

### 重复点播 30 分钟

模拟 SIP 每秒发起 20 次点播，合计 36,000 次，UDP 和 TCP 分别 12,000、24,000 次。每次核对 3 个不同序号和内容的 RTP/PS 视频帧，共 108,000 帧，0 次失败，0 次源队列溢出。每 200 次在 GC 后采样，含初始、SIP 事务释放及关停共 183 个样本。该负载使用小型合成帧，测量点播反复建连与销毁。

| 时间点 | live heap KiB | runtime sys KiB | RSS KiB | 文件描述符 | goroutine |
| --- | ---: | ---: | ---: | ---: | ---: |
| 初始 | 667 | 12890 | 14024 | 10 | 6 |
| 5 分钟 | 5155 | 28698 | 26896 | 10 | 6 |
| 15 分钟 | 5192 | 28954 | 27712 | 10 | 6 |
| 30 分钟 | 5257 | 28954 | 28096 | 10 | 6 |
| 采样峰值 | 5284 | 28954 | 28240 | 10 | 6 |
| 停止点播再等 33 秒 | 1269 | 28954 | 27680 | 10 | 6 |
| 关闭网关后 | 1238 | 28954 | 24776 | 9 | 2 |

SIP 事务定时器释放后，堆回落约 3.9 MiB，文件描述符和协程回到初始值。停播后的 RSS 比初始高 13,656 KiB，运行时仍保留已申请空间，活堆也比初始高 602 KiB。不同口径独立记录。尚需在现场 Windows 同时测量工作集、PrivateBytes、FFmpeg 子进程及 4K 重滤镜下的队列趋势和浏览器有效帧间隔。主备输入与断线相关证据见[主备恢复](source-recovery.md)。
