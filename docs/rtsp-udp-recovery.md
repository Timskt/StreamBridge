# RTSP 输入的 UDP 重排、TCP 音频时钟与分片

2027-01-02 在 Linux amd64、i7-10700K 和 Go 1.27.5 上对照 `8e96301`。网关使用 gortsplib v5.7.1。回环摄像机通过 SETUP 协商的 UDP 端口发送 H.264 分片和 G.711 A-law，测试检查 PS 内容、AU 和时间线。H.265 另在解包器层验证。接收端像素解码、现场设备和长时占用需另验。

## 网关侧变化

- `lost_packets` 现在按选中轨道的 SSRC 和序号统计。UDP 沿用库的 64 包重排窗口，回调后只累计同一 SSRC 的前向缺口。切换 SSRC 时重建序号基准，视频重置分片、等待带参数集的随机访问帧。音频换源和丢包独立。TCP 沿用逐轨位图，默认自动协商、来源地址和端口检查、RTCP 反馈均走原路径。
- UDP 重排后的 G.711 时钟单独回退时，按上一包每声道样本数与实际单调时间间隔中较大者接续。交错 TCP 先确认两包连续再接续。按有符号 32 位模差识别正常回绕。视频 PTS 仍允许 B 帧重排。
- 解包器完成大量短 FU 后，底层分片数组可能继续引用每个 UDP 接收缓冲。现在将 FU 载荷的剩余容量计入 512 KiB 的解包器回收阈值，进入和退出大帧区间时在完整 AU 边界释放。连续大帧复用解包器，DTS、参数集与 8 MiB AU 上限独立。该阈值用于帧后回收，重组期间仍会持有当前帧的分片缓冲。[分片和队列上限](queue-observability.md#解包时的超限分片内存和-b-帧时钟)

## 本机验证

| 用例 | 观察结果 |
| --- | --- |
| `TestRTSPUDPSSRCChange` | 视频、音频旧序号均为 1001。两个新 SSRC 各从 19000 开始时，原版误计 35,996 包丢失，修复后为 0。再跳过 98 个视频包，准确报告 98。也覆盖新 SSRC 序号恰好连续的情况。 |
| `TestRTSPUDPSSRCRejoinAfterBackwardSequence` | 新视频 SSRC 以序号 100 开始，先发 64 个预测包，再发完整 IDR 和下一张预测帧，同一 PLAY 内恢复。初始 64 包的依赖边界见下节。 |
| `TestRTSPUDPReorderedFragmentAndAudioLossAcrossWrap` | 连续 64 组，每张视频先发两次 FU 末片，再发中片、首片。音频每对先发两次后包，后发前包。两轨均跨 16 位序号和 32 位时钟回绕。逐包比对 64 张重组图像和 128 包音频载荷、时间戳，丢包为 0。再丢 1 包音频，视频预测帧继续。再丢 1 个 FU 中片，跳过残片和依赖帧，从带 SPS、PPS 的 IDR 恢复。合计丢 2 包。 |
| `TestRTSPUDPClockRestartAudio` | SSRC 保持，序号 65535 → 0，8 kHz 音频时钟从 80,000,320 重置到 0。原版 AU 的 90 kHz PTS 从 3,600 降为 −900,000,000，PS 会持续拒绝倒退的音频 DTS。修复后七包音频逐个验证 AU 与 PS，时间前进，视频预测帧照常送达。 |
| `TestVideoTrackShortUDPFragmentsReleaseStorage` | 453 个短分片组成约 56 KiB 的 H.264 或 H.265 图片。完整帧后旧解包器释放，保留 DTS 提取器。正好 8 MiB 及超限 1 字节的独立边界回归通过。 |
| `TestRTSPAutoTransportFallsBackBeforeVideoWatchdogExpires` | 自动模式下 UDP 收不到任何包时，依赖继续切换到 TCP。较短读超时下视频看门狗仍允许协商，收到 IDR 且来源重连次数为 0。 |

本轮 `internal/source` 和 `internal/media` 共 128 个纯 Go 顶层用例在 Standard、Standard race、Lite race、Lite-Web race 各通过一轮，两包 vet 通过。UDP 重点用例另跑 race 15 轮。`CGO_ENABLED=0` 时，`internal/source` 的 Windows amd64、Linux ARMv7、macOS arm64 测试二进制交叉编译通过，原生执行待验。以下命令可复测。

```sh
go test -p 1 -race -count=15 -run '^Test(RTSPUDP.*|VideoTrackShortUDPFragmentsReleaseStorage|VideoSequenceHandlesSSRCSwitch)$' ./internal/source
go test -p 1 -race -count=1 -run '^Test(RTSPAutoTransport.*|RTSPG711PayloadLifetime|RTSPAudioLoss.*|VideoTrackFragmentedRTPBudget|VideoTrackLargeBufferedAUSurvivesMissingMarker)$' ./internal/source
go test -p 1 -run '^$' -bench '^BenchmarkVideoTrackFragments$' -cpu=1 -count=3 -benchtime=300ms -benchmem ./internal/source
```

### 成本

所有新增状态在一条输入连接内共享。音频序号只保留 SSRC、下一序号和是否已开始。时钟及解包器各加一个 32 位计数。无新增每目标状态、媒体复制、协程、定时器或第二个重排窗口。H.264 普通分片单核三轮中位数，64 KiB 为 14.08 → 14.33 µs，2 MiB 为 429.28 → 438.45 µs，每帧均为 4 次分配。该基准含解包和重组，不含网络。

独立 Go 进程保留同一解包轨道，先送 4,096 片、每片 64 字节有效内容、载荷切片容量 1,461 字节，再送 30 个两片小帧。各采样点释放交付结果、强制两轮 GC 并保留轨道。H.264 与 H.265 各跑三次，初始、大帧后、小帧后的 Go 存活堆，基线均为 392 → 6,648 → 6,648 KiB，修复后均为 392 → 392 → 395 KiB。此处只测已交付 AU 在解包器中的引用，整机 RSS 与持续负载另测。[资源测量口径](performance-soak.md)

## 交错 TCP 的 G.711 时钟重启

G.711 独立于视频计时。摄像机在原 SSRC 上保留序号、把采样时钟归零，会导致网关输出倒退的 AU 时间戳。PS 封装器随后拒绝音频，直至 DTS 追上。修复前在 TCP 回环将 8 kHz 时钟分别从 240,320 和 80,000,320 归零。第四包 AU 的 PTS 分别为 −2,699,977 和 −899,999,977 tick，等待 PS 各 3 秒超时。以上是注入时间戳的短测，负值的尾数取决于两轨起始时间。

TCP 复用每轨已确认的最高序号，保留原有缺包统计。迟到、重复与尚待确认的大跨度序号跳变不向音频时钟提交时间戳。确认同一 SSRC 的音频回退需要两包都在旧时钟之前、序号相邻、步长至少覆盖第一包每声道采样数，允许静音抑制产生的间隔。两包的到达间隔和采样时长均受读超时约束。首包按原始到达时刻接续，第二包接着发布。连续 20 ms 音频仅在确认回退时多等一包。单个坏时间戳后若恢复原时间线，丢弃坏包。相邻 RTP 时戳按有符号模差解释，跨度达到半圈时无法单凭两包判断方向。

每条输入增加一个包指针和一个到达时刻。仅发现回退才引用现有交错帧，帧体受 16 位长度上限约束。下个有效音频包会消耗、替换或清除候选。视频重新同步、超过读超时后的下一张完整视频帧以及结束拉流也会释放引用。无新增缓冲复制、计时器、协程或每目标状态。

| 用例 | 本机结果 |
| --- | --- |
| `TestRTSPTCPClockRestartAudio` | 两种回退均验证 7/7 包 AU 和 PS 载荷、PTS、DTS，第二组跨序号 65535 → 0。视频下一张预测帧照常输出，零重连。 |
| `TestRTSPTCPAudioLateAndDuplicateAcrossWrap` | 序号及采样时钟自然回绕，迟到和重复包未被重放。缺口在收到后继包时按原规则计 1，时间线保留缺口。 |
| `TestRTSPTCPAudioIsolatedBadTimestamp` | 单个异常包被丢弃，原轨下一包仍为相对 3,600 tick。 |
| `TestRTSPTCPAudioRestartWithSilence` | 不等长音频和静音间隔、重复及倒序包混合。确认跨序号回绕，原采样间隔保留。 |
| `TestRTSPTCPAudioProbeEndsAtVideoRecovery` | 视频损坏再从 IDR 恢复时，旧候选音频被清除。 |
| `TestTCPAudioProbe` | 双声道每声道采样数、采样时钟和序号同时回绕、过短步长、倒序、重复、缺口、换 SSRC、超时与大跳。 |

加上 TCP 回归后，两个包的 134 项纯 Go 顶层测试在 Standard、Standard race、Lite race、Lite-Web race 均通过，vet 通过。定向 race 15 轮通过。单核三轮微测中，连续序号和回退检查每包 4.36 ns，确认两包约 18.9 ns，均为 0 B、0 次分配。计时只覆盖序号和时间判断，独立于网络、解码和封装。

```sh
go test -p 1 -race -count=15 -run '^Test(TCPAudioProbe|RTSPTCP(ClockRestartAudio|Audio.*)|RTSPUDP.*|InterleavedLoss.*|RTSPAudioLossKeepsPredictiveVideo|RTSPG711PayloadLifetime|VideoTrackH264ReorderAfterReset|RTSPExtendedPTSAndRTPTimestampWrap)$' ./internal/source
go test -p 1 -run '^$' -bench '^BenchmarkTCPAudioClockGuard$' -cpu=1 -count=3 -benchtime=250ms -benchmem ./internal/source
```

## gortsplib v5.7.1 的边界

UDP 接收器在网关回调之前按格式重排。旧序号 1001 切换新 SSRC，首序号为 100 或 1005 时，回环各等 3 秒仍未收到首个完整 IDR。回退时库会连续丢弃最多 64 个被视为旧包的包。小幅前跳时会等待重排窗口。旧窗口残留的 IDR 也可能在换源时先被交付。音频与 RTCP 包仍在到达时，自动协商的无包回落条件可能不成立。网关层只能处理进入回调的包。

另用独立依赖副本验证了在 SSRC 变化时清空旧窗口、重置报告基准及处理时间戳回绕的候选补丁。候选仅用于对照，当前项目仍使用原版依赖。三轮真实 UDP 回环中，新初始序号 100、1005、19000 均立即交付，旧窗口残留图像清空。收到的 RTCP Receiver Report 从旧 SSRC 111、累计丢包 5200、扩展序号 70739、LSR 111，变为新 SSRC 222、累计丢包 0、扩展序号 5203、LSR 222。固定 20 ms 包间隔跨 32 位回绕时，库的抖动估值从 268,435,456 tick 降至 1 tick 以内。候选增加每个 RTP 接收器 8 字节，单包基准仍为 8 B、1 次分配。上游选版及现场兼容性待验证。
