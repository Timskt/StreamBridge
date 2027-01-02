# 本机测试信号源

`test-source` 可以在本机生成测试画面，验证网关输入、预览、滤镜和适配器。Standard、Lite、Lite-Web 都有 HTTP MJPEG 和回环 RTSP/TCP。Standard 还支持 HTTP 视频文件循环与 RTSP 故障演练。

```sh
streambridge test-source --listen 127.0.0.1:8090 --mode calibration --rtsp-listen 127.0.0.1:8555
```

`--listen` 接收 IPv4 地址和端口。`GET /stream.mjpg` 和 `GET /telemetry.json` 使用 Bearer 认证，`GET /health` 提供基本状态。省略 `--token` 时随机生成临时测试码，仅在启动时显示一次。指定固定测试码时不回显。MJPEG 最多同时服务 4 个客户端。每帧含 `X-Frame-Number` 和 `X-Timecode`，可检查画面是否持续变化。

HTTP 的 `--mode` 支持 motion、colorbars、grid、calibration、gradient 和 timecode。`--frames-dir` 受 64 张、单帧 8 MiB、总计 32 MiB 限制，图片按文件名循环。

视频循环使用受控素材目录。--video sample.mp4 只接受 STREAMBRIDGE_ASSETS 中已通过目录校验的视频，启动时以单线程 FFmpeg 解码为最多 64 张共享 JPEG 帧，退出转换进程后再接受客户端连接。素材、暂存目录和帧缓存都受大小上限保护。

```sh
STREAMBRIDGE_ASSETS=/var/lib/streambridge/assets \
  streambridge test-source --video sample.mp4 --mode motion --fps 10
```

## RTSP 测试摄像机

指定 `--rtsp-listen` 启动 RTSP/TCP，监听地址必须为回环 IP，如 `127.0.0.1:8555` 或 `[::1]:8555`。路径固定为 `/test/live`，支持 Bearer 或 Digest 用户 `streambridge-test`，密码使用同一次启动的测试码。默认循环播放内嵌 H.264 合成运动图，320×180、10 fps、每秒一个 IDR，只有视频轨道。HTTP 的分辨率、帧率、模式、图片目录和视频文件选项只影响 MJPEG。内嵌 RTSP 视频无需 FFmpeg。

## Standard 回环故障演练

在第一个终端启动测试源。两处监听都必须使用回环 IP。事件只作用于本进程的合成 RTSP 流，系统网络设置和其他来源独立运行。

```sh
streambridge test-source --listen 127.0.0.1:8090 --rtsp-listen 127.0.0.1:8555 \
  --rtsp-duration 5m \
  --rtsp-fault 3:audio-loss --rtsp-fault 5:jump:+250ms \
  --rtsp-fault 8:video-loss --rtsp-fault 15:reorder \
  --rtsp-fault 24:offline:300ms --rtsp-fault 26:jump:-10ms
```

将以下独立配置保存为 `drill.yaml`。在第二个终端为网关注入 `TEST_RTSP_TOKEN` 和 `TEST_READER_PASSWORD`。前者用上一步随机生成的测试码，后者供下游播放器使用，两个变量分别设置。执行 `streambridge validate --config drill.yaml` 和 `streambridge run --config drill.yaml`。用支持 RTSP/TCP 的本机播放器连接网关 `127.0.0.1:8554` 的 `/live/drill`，以 `reader` 身份播放。此示例使用按需拉流，播放器开始点播后才会执行演练。

```yaml
rtsp_listen: 127.0.0.1:8554
sources:
  - id: drill
    url: rtsp://streambridge-test:${TEST_RTSP_TOKEN}@127.0.0.1:8555/test/live
    rtsp_transport: tcp
    on_demand: true
    rtsp_outputs:
      - path: /live/drill
        username: reader
        password: ${TEST_READER_PASSWORD}
```

演练增加单声道 8 kHz G.711 A-law 静音轨，每 20 ms 发 160 字节。所有读者共用一条时间线。首个成功的 PLAY 从第 1 帧开始计数，仅 SETUP 或所有会话关闭时暂停计数。下一组读者从新的 IDR 继续，已执行的事件不会重放。重跑相同脚本需要重启测试源。

| `--rtsp-fault` 示例 | 在指定视频帧执行一次的动作 |
|---|---|
| `3:audio-loss` | 丢弃该帧对应的首个 PCMA 包，序号与时间戳照常前进。检查同段视频能否连续解码。 |
| `8:video-loss` | 丢弃该帧首个视频 RTP 包。检查下一完整随机访问帧和参数集恢复。 |
| `15:reorder` | 交换同帧的前两个 RTP 包，保留各自序号。统计时应区分迟到包和实际丢包。 |
| `24:offline:300ms` | 在第 24 帧前断开现有 RTSP 会话。停机期间已认证的 DESCRIBE、SETUP 和 PLAY 返回 503。恢复并重连后第 24 帧为 IDR。停机范围 100 ms 到 30 s。 |
| `26:jump:-10ms` | 音视频 RTP 时间戳同时增加指定偏移，之后保持该偏移。可前跳或回跳，每次非零，绝对值最多 10 s。 |

每项最多 64 字节，帧号严格递增，范围 2–18000，最多 32 项。停机和跳时精确到整毫秒。`--rtsp-duration` 从监听启动后按实际经过时间计时，包含等候点播、停机、重连退避。默认或零为一小时，非零限 1 秒到 1 小时，至少覆盖最后一个事件的帧时间和全部停机时长。请为启动播放器和重连预留余量。到期同时关闭 HTTP、RTSP 和现有连接。

### 查看进度与核验播放

在注入测试码的 Bash 终端查询演练状态。请求头从标准输入传给 curl。

```sh
printf 'Authorization: Bearer %s\n' "$TEST_RTSP_TOKEN" | curl -fsS -H @- http://127.0.0.1:8090/telemetry.json
```

演练期间，`rtsp.frame` 是视频帧进度，顶层 `frames` 仍是 MJPEG 帧数。`sessions` 包含 SETUP，`playing` 为在播会话数，`starts` 统计从无人观看到开始播放的次数。`applied/total`、`last`、`next_frame` 跟踪事件，`audio_loss`、`video_loss`、`reordered`、`jumps` 和 `clock_ms` 记录注入次数与累计时间偏移。`offline` 表示当前停机，`outages` 记录停机次数，`recoveries` 只计停机后的新 PLAY。播放验收还需比较接收端连续帧内容、时间戳、最长间隔与声音。

一个发布协程复用一只定时器，无读者时停止计时并休眠。固定 H.264 样本上限 256 KiB，单个访问单元上限 8 MiB。最多 4 个 RTSP 会话，每个写队列 64 包。第 5 个 SETUP 返回 503。慢接收端的独立回环验证见[解码与弱网交叉验证](performance-soak.md#解码与弱网交叉验证)。

示例中的相邻视频分片对调会打断当前解码链。接收端要等下一个完整 IDR 恢复。两片都到达时，网关能把同帧内的缺口补齐，最终 `lost_packets` 应为 2，分别对应第 3 帧和第 8 帧各一次丢包。直接使用 gortsplib v5.7.1 的原始 TCP 回调会将相邻倒序计为很大的无符号差值。对照测试中原始回调报 65,538。网关使用分轨计数，实测结果见[交错传输与丢包统计](verification.md#rtsp-交错传输与丢包统计)。

`go test -race -count=3 -v -run '^TestRTSPFault' ./cmd/gateway` 使用本机 TCP、真实 RTSP 输入和 PS 封装。`TestRTSPFaultSourceRecovery/decoded` 额外用单线程 FFmpeg 比较解码像素。Linux amd64 三轮上述事件序列，每轮收齐 84 包 PCMA、18 张连续变化且与参考一致的画面。首个 IDR 等待 1.91–1.98 ms，最长画面间隔 700–702 ms，掉线前后画面间隔 429–448 ms，PS 中音频时间戳相对最近视频最多领先 80.24 ms。测试将重连退避设为 30–60 ms，网关示例沿用默认退避。每轮结束订阅与会话清空，5 秒时限到达后两个监听关闭。上述时间测于本机输入到 PS 路径，浏览器、GB 平台和现场设备需分别验收。
