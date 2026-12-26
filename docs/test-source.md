# 本机测试信号源

Standard 版的 test-source 用于浏览器预览、弱网恢复、滤镜和适配器联调。它只监听本机或显式指定的 IPv4 地址，不连接摄像机、GB 平台或云台。

```sh
streambridge test-source --listen 127.0.0.1:8090 --mode calibration --rtsp-listen 127.0.0.1:8555
```

HTTP 信号源提供 /stream.mjpg、/health 和受 Bearer 保护的 /telemetry.json。MJPEG 部分包含 X-Frame-Number 和 X-Timecode，便于检查帧是否持续变化。motion、colorbars、grid、calibration、gradient 和 timecode 模式在固定画布上生成可复现样本。--frames-dir 受 64 张、单帧 8 MiB、总计 32 MiB 限制，并按文件名循环。

视频循环使用受控素材目录。--video sample.mp4 只接受 STREAMBRIDGE_ASSETS 中已通过目录校验的视频，启动时以单线程 FFmpeg 解码为最多 64 张共享 JPEG 帧，退出转换进程后再接受客户端连接。素材、暂存目录和帧缓存都受大小上限保护。

```sh
STREAMBRIDGE_ASSETS=/var/lib/streambridge/assets \
  streambridge test-source --video sample.mp4 --mode motion --fps 10
```

--token 可固定测试码，省略时随机生成并仅显示在启动输出中。HTTP 客户端最多 4 个，测试信号源不会写入日志、配置或部署包。
