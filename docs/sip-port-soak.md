# SIP 来源端口轮换与资源回收

## 复测

`TestRepeatedPlayback` 使用回环 UDP 注册，顺序测试 UDP 媒体后 BYE、TCP 媒体后 BYE、TCP 接收端主动断开。每通点播验证 INVITE 与 ACK、三个 PS/RTP 帧的时间戳、序号、SSRC 和尾部 NAL 载荷，再确认对话、媒体端口和订阅已释放。测试源只允许一个会话。平台的注册及注销地址固定，`-playback-rotate-port` 让每通呼叫使用操作系统分配的临时 SIP 源端口，同一通呼叫沿用同一套接字。响应必须由网关的原监听端口返回。

```sh
GOMAXPROCS=2 go test -p 1 -v -count=1 -run '^TestRepeatedPlayback$' ./internal/gb28181 -playback-soak=90s
GOMAXPROCS=2 go test -p 1 -v -count=1 -run '^TestRepeatedPlayback$' ./internal/gb28181 -playback-soak=90s -playback-rotate-port
```

省略 `-playback-soak` 可快速跑 24 通，跳过事务等待采样。指定持续时间后每秒发起 20 通，按注册完成、每 200 通及最后一次、等待事务计时器、管理器关闭四个阶段采样。等待时间为 `max(Timer_J, Timer_L) + 1s`，本次为 33 秒。长测需把 `go test -timeout` 设得比总时长更长。

`distinct_sip_ports` 统计实际点播端口数，固定 8 KiB 位图处理端口重用。`udp_pool_entries` 取自 sipgo 公开的 `TransportLayer().Pool("udp").Size()`，统计地址映射数量。同一个 UDP 套接字可对应多条映射。每次采样强制 GC，仅测试进程使用。标准测试断言关闭后映射归零，计时器结束后的保留条数作为单独诊断值记录。

## Linux 本机结果

2027-01-02，Go 1.27.5、Linux amd64、sipgo v1.7.5、GOMAXPROCS=2。两个独立测试进程各完成 1800 通、5400 个 PS/RTP 帧。固定端口组实际使用 1 个来源端口，轮换组使用 1740 个。以下各列按注册就绪、最后一通后、等待 33 秒、管理器关闭后的顺序记录，内存单位为 KiB。

| 指标 | 固定端口 | 每通新建套接字 |
| --- | --- | --- |
| UDP 地址映射 | 2 → 2 → 2 → 0 | 2 → 1742 → 1742 → 0 |
| GC 后存活堆 | 512 → 4639 → 711 → 718 | 511 → 4829 → 907 → 713 |
| Go Sys | 12062 → 21606 → 21606 → 21606 | 7966 → 17510 → 17510 → 17510 |
| RSS | 14428 → 24948 → 24696 → 20292 | 14440 → 25240 → 25040 → 21008 |
| 文件描述符 | 10 → 10 → 10 → 9 | 10 → 10 → 10 → 9 |
| 协程 | 6 → 6 → 6 → 2 | 6 → 6 → 6 → 2 |

等待后两组的存活堆相差 196 KiB，管理器关闭后相差 5 KiB。新端口组的映射随不同地址增长，媒体端口、文件描述符和协程均已回收。存活堆还包含测试工具、播放历史、运行时缓存等，单轮差值无法精确分摊到每条映射。此处验证协议和资源，真实画面解码与 Windows 工作集另测。

## 生产处置与上游依赖

2027-01-02 对照当前依赖 v1.7.5 和公开发行版 v1.7.6。两版 `transport_udp.go` 的差异仅涉及解析错误日志级别。监听循环将来源地址登记到连接池，并在本地集合中保留至读循环退出。`Pool.Delete` 只影响连接池。提前删除地址还会与异步服务端事务获取回包连接竞争。`ServeUDP` 公开入口只提供整个监听的生命周期，`WithTransportLayerTransports` 接受具体 UDP 实现。依靠轮换监听、删除活动池条目或修改来源地址，均无法对现有事务和回包端口提供同等保证。[上游版本](https://github.com/emiago/sipgo/releases/tag/v1.7.6) · [UDP 监听](https://github.com/emiago/sipgo/blob/v1.7.6/sip/transport_udp.go) · [回包连接选择](https://github.com/emiago/sipgo/blob/v1.7.6/sip/transport_layer.go)

建议的最小上游改动尚待评审。为使用固定本地 UDP 监听的应用提供可选模式，入站请求携带接收它的本地监听标识，交由服务端事务和无状态响应按该标识取得同一监听。保留实际来源地址和现有 Via、received、rport 目的端口计算，沿用客户端固定本地绑定和事务重传。该模式只维护本地监听键，按外部地址登记的两处映射都可省去。默认模式继续支持一般应用的远端复用。接入前应复测同一远端对应多个本地监听、源端口变化、并发重传、迟到 ACK/CANCEL、无状态应答、续期、注销和在播持续性，并对照本页两组计数。
