# SIP 来源端口轮换与资源回收

## 复测

`TestRepeatedPlayback` 使用回环 UDP 注册，顺序测试 UDP 媒体后 BYE、TCP 媒体后 BYE、TCP 接收端主动断开。每通点播验证 INVITE 与 ACK、三个 PS/RTP 帧的时间戳、序号、SSRC 和尾部 NAL 载荷，再确认对话、媒体端口和订阅已释放。测试源只允许一个会话。平台的注册及注销地址固定，`-playback-rotate-port` 让每通呼叫使用操作系统分配的临时 SIP 源端口，同一通呼叫沿用同一套接字。响应必须由网关的原监听端口返回。

```sh
GOMAXPROCS=2 go test -p 1 -v -count=1 -run '^TestRepeatedPlayback$' ./internal/gb28181 -playback-soak=90s
GOMAXPROCS=2 go test -p 1 -v -count=1 -run '^TestRepeatedPlayback$' ./internal/gb28181 -playback-soak=90s -playback-rotate-port
```

省略 `-playback-soak` 可快速跑 24 通，跳过事务等待采样。指定持续时间后每秒发起 20 通，按注册完成、每 200 通及最后一次、等待事务计时器、管理器关闭四个阶段采样。等待时间为 `max(Timer_J, Timer_L) + 1s`，本次为 33 秒。长测需把 `go test -timeout` 设得比总时长更长。

`distinct_sip_ports` 统计实际点播端口数，固定 8 KiB 位图处理端口重用。`udp_pool_entries` 取自 sipgo 公开的 `TransportLayer().Pool("udp").Size()`。`client_tx` 和 `server_tx` 分别统计仍在分发响应和处理请求或重传的事务。每次采样强制 GC，仅测试进程使用。测试断言在听时只保留本地地址，计时器结束后事务归零，关闭后映射归零。

## 固定本地监听与事务回收

每个管理器只在 sipgo 连接池登记一个绑定的本地 UDP 地址，使用一个收包循环和一块 65,535 字节缓冲，超过 sipgo 数据报上限的输入整包丢弃。入站请求交给 `sip.NewServerTx`，出站 REGISTER 和 MESSAGE 由 `sipgo.Client` 构造，调用 `NewClientTransaction`，在 `Init` 发包前登记响应路径。事务使用 sipgo 的状态机、重传和超时。登记按事务键存活，`OnTerminate` 移除。高峰内存受事务速率和保留时间影响，迟到重传需要保留原应答。关停先停止新请求，处理完已有请求、媒体及注销，再关闭套接字并释放事务表。提前关闭时 sipgo 已接受 INVITE 的 Timer L 仍可能持有事务至原 32 秒期限，管理器会断开它对媒体和业务状态的引用。

平台身份始终使用收包来源地址。带空 `rport` 时回复至实际源端口，否则按顶层 Via 端口和实际来源 IP 发回。主机不同补 `received`。无状态响应、CANCEL 和有状态对话使用同一策略，诊断中的 `response_route` 反映实际目的端口。2xx ACK 在继续读 BYE 前确认，非 2xx ACK 仍交给匹配的 INVITE 事务。错误 ACK 静默丢弃。

2027-01-02 Linux amd64、Go 1.27.5、GOMAXPROCS=2、sipgo v1.7.5，两个独立测试进程各完成 1800 通、5400 个 PS/RTP 帧，轮换组使用 1755 个不同端口。以下各列依次为注册就绪、最后一通后、等待 33 秒和管理器关闭后的实测值。

| 指标 | 固定端口 | 每通新建套接字 |
| --- | --- | --- |
| UDP 地址映射 | 1 → 1 → 1 → 0 | 1 → 1 → 1 → 0 |
| 服务端事务 | 0 → 1066 → 0 → 0 | 0 → 1066 → 0 → 0 |
| GC 后存活堆 KiB | 545 → 4623 → 729 → 650 | 544 → 4619 → 726 → 647 |
| RSS KiB | 14560 → 25004 → 24760 → 20628 | 14512 → 25136 → 24820 → 21304 |
| 文件描述符 | 10 → 10 → 10 → 9 | 10 → 10 → 10 → 9 |
| 协程 | 6 → 6 → 6 → 2 | 6 → 6 → 6 → 2 |

`TestSIPListenerRotatingSourcePorts` 用不同端口答复注册及注销，核对 OPTIONS 的 `received`、`rport` 与逐字节重传。`TestSIPListenerViaReturnPort` 和 `TestSIPListenerViaDialogAndCancel` 覆盖省略 `rport`、大小写混合、异常 ACK、无状态 400、不同来源和应答端口下的 INVITE、ACK、BYE、CANCEL 及 487。上述均为本机协议验证。

## 35 分钟来源端口轮换

2027-01-02，使用 `6ba5914` 的单端口监听，在同一台 Linux amd64 机器以 Go 1.27.5 运行。按实际经过的时间停止接单，35 分钟完成 41,995 通，共核对 125,985 个 PS/RTP 帧，使用 21,845 个不同的 SIP 来源端口。下面的命令为复测留出事务过期和关停时间。

~~~sh
GOMAXPROCS=2 go test -p 1 -v -count=1 -timeout=40m -run '^TestRepeatedPlayback$' ./internal/gb28181 -playback-soak=35m -playback-rotate-port
~~~

| 实测量 | 注册后 | 最后一通 | 等待 33 秒后 | 管理器关闭后 |
| --- | ---: | ---: | ---: | ---: |
| UDP 地址映射 | 1 | 1 | 1 | 0 |
| 服务端事务 | 0 | 1067 | 0 | 0 |
| GC 后存活堆 KiB | 544 | 4641 | 744 | 665 |
| Go Sys KiB | 12318 | 21862 | 21862 | 21862 |
| RSS KiB | 14660 | 18824 | 18580 | 12988 |
| 文件描述符 | 10 | 10 | 10 | 9 |
| 协程 | 6 | 6 | 6 | 2 |

210 个在播采样点中，服务端事务最高 1068，RSS 峰值 26,024 KiB。跳过最初一分钟后，前 30 个与最后 30 个样本的存活堆中位数分别为 4624.5 和 4637.5 KiB。所有采样点的客户端事务为零。统计包含测试平台、生成的媒体帧和 Go 运行时。此项按协议和载荷验收，连续像素解码另见[摄像机与本机双接收端](verification.md#授权摄像机和本机双-gb-接收端)。

## 改动前的 Linux 本机结果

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

## 原因与上游依赖

2027-01-02 对照当前依赖 v1.7.5 和公开发行版 v1.7.6。两版 `transport_udp.go` 的差异仅涉及解析错误日志级别。监听循环将来源地址登记到连接池，并在本地集合中保留至读循环退出。`Pool.Delete` 只影响连接池。提前删除地址还会与异步服务端事务获取回包连接竞争。`ServeUDP` 公开入口只提供整个监听的生命周期，`WithTransportLayerTransports` 接受具体 UDP 实现。依靠轮换监听、删除活动池条目或修改来源地址，均无法对现有事务和回包端口提供同等保证。[上游版本](https://github.com/emiago/sipgo/releases/tag/v1.7.6) · [UDP 监听](https://github.com/emiago/sipgo/blob/v1.7.6/sip/transport_udp.go) · [回包连接选择](https://github.com/emiago/sipgo/blob/v1.7.6/sip/transport_layer.go)

网关利用单监听架构直接使用上述公开事务接口。sipgo 仍负责 SIP 解析、构造、事务状态机、超时与重传。不同管理器的连接池和事务索引各自独立。
