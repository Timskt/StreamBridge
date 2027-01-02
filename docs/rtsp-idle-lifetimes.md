# RTSP 只查询媒体信息时的订阅回收

## 资源归属

播放器或监控工具可能只发 DESCRIBE 查询 SDP，随后通过 OPTIONS 保活。旧实现把这次查询挂在控制连接上，直到建立会话、改查其他路径或断开才释放。按需源可能因此继续拉流，有会话上限的源也会一直占用一个名额。

共享 RTSP 路径在 DESCRIBE 请求处理期间持有订阅。最后一个请求结束且没有 SETUP、PLAY 或 PAUSE 会话时，路径进入 10 秒空闲宽限期。仅发送 OPTIONS 的客户端可以保持 TCP 连接。宽限结束后，路径释放订阅和工作协程。上游的其他消费者和独立空闲策略仍然有效。

延迟的 SETUP 重新校验当前路径与凭据，必要时重新订阅并等候带参数集的随机访问帧。双轨 SETUP 只占一个会话。路径在等待期间被替换或第二轨指向另一条流时，返回 454，客户端需重新协商。已建立会话的 PAUSE 继续保留恢复所需的轨道状态。

所有读者共用路径的空闲计时器和同一条 AU 订阅。到期时在锁内复查使用情况。若空闲关闭已开始，新请求等旧订阅释放后再争用名额。实现移除了按 TCP 连接保存查询路径的映射，控制连接增加时无需额外的查询计时器或工作协程。

## 本机复测

```sh
go test -p 1 -race -count=3 -run 'TestDescribeOnly|TestReaderJoin|TestReplaceInput|TestPrivateRoute' ./internal/rtspout
go test -p 1 -race -count=1 ./internal/rtspout ./internal/media
go test -p 1 -race -tags lite -count=1 ./internal/rtspout
go test -p 1 -race -tags liteweb -count=1 ./internal/rtspout
```

2027-01-02，Linux amd64、Go 1.27.5、gortsplib v5.7.1。修复前，模拟源唯一名额在 DESCRIBE 返回 12 秒后仍未释放。修复后，`TestDescribeOnlyReleasesDemandAndAllowsDelayedSetup` 在原控制连接上观察到订阅释放和再次激活，随后核对四个连续 H.264 访问单元的完整载荷、时间戳、SSRC 与序列号，以及一包 G.711 A-law 载荷。`TestDescribeOnlyReleasesRetiredRoute` 验证换凭据立即释放旧路径的等待计数，旧凭据不能启动新输入。定向 race 三轮共 27 项通过，两个包的 Standard 和 race 各 111 项通过，RTSP 包的 Lite 与 Lite-Web race 各 15 项通过。

本组只用回环 RTSP/TCP 和合成压缩数据验证生命周期与 RTP 分片重组。画面解码、长期 RSS 和 Windows 现场另验。
