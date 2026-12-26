# 多画面拼接与同源回看

Standard 版可把 2–4 个直连 RTSP 画格合成一路 H.264。拼接源可以分发到 GB28181、RTSP、SRT 与 WHIP。画格引用同一来源时共用 RTSP 拉流与订阅。相同来源和延迟的画格共用解码，每个拼接源使用一个合成编码器。

## 画中画示例

此配置把同一摄像机的实时画面放在底层，将一秒前的画面放在右下角。将地址和输出路径换为现场配置。下列地址指向本机测试服务。

    rtsp_listen: 127.0.0.1:8555
    sources:
      - id: camera
        url: rtsp://127.0.0.1:8554/test/live
      - id: review
        composite:
          sources: [camera, camera]
          layout: free
          width: 1280
          height: 720
          fps: 10
          bitrate_kbps: 1500
          tile_transforms:
            - privacy_masks: [{x_percent: 0, y_percent: 0, width_percent: 20, height_percent: 25}]
            - x_percent: 65
              y_percent: 65
              width_percent: 32
              height_percent: 32
              delay_seconds: 1
              privacy_masks: [{x_percent: 0, y_percent: 0, width_percent: 20, height_percent: 25}]
        rtsp_outputs:
          - path: /review
            username: viewer
            password: ${REVIEW_RTSP_PASSWORD}

省略 `layout` 或填 `grid` 时，画格按 `columns` 从左到右、从上到下排列。选择 `free` 时，各画格使用画布百分比矩形，后声明的画格覆盖先声明的画格。坐标默认为 0，宽高默认为 100，宽高至少 5%。每个画格通常等比缩放，空余部分填黑。输入裁剪、旋转、镜像、色彩调整及画格内缩放仍可单独设置。

## 延迟与音频

`delay_seconds` 接受 0–60 秒的整数。延迟画格在拼接有人观看时开始积累压缩帧，准备完毕后与实时格一起输出。首次起播还要等对应轨道的随机访问帧。各画格输出使用当前时间轴。选择 `audio_source` 可直通拼接所用摄像机的一路实时 G.711 A/μ-law，静音时省略该字段。延迟仅作用于视频，音频不随延迟画格回放。

按需 RTSP DESCRIBE、GB 平台或浏览器预览可能有更短的起播等待时限。把延迟设在接收端等待预算以内，或为该合成源配置一个持续订阅的主动输出，让长时移缓存先就绪。示例中通过环境变量提供 RTSP 读者密码。

每个被延迟的摄像机在单个合成任务内共用一个环形缓存，由最慢的画格释放过期引用。每个缓存最多保留 32 MiB 压缩视频和 4096 帧。4 Mbit/s、60 秒的平均数据量约为 29 MiB，码率突发可能超限。超限后工作进程停止并按退避策略重试，日志提供原因。建议缩短延迟或选择较低码率的输入。最后一个订阅者离开后，释放环形缓存、输入订阅和 FFmpeg 进程。无延迟的输入不分配环形缓存。

不同延迟需要独立解码状态，占用独立解码轨道。把同一摄像机的实时全景与裁剪细节放在同一个布局、同一个延迟时，两个画格共用一个解码轨道。工作进程继续使用 `filter_max_workers` 的共享并发上限。输出限制为 2,073,600 像素和 30 fps，低配设备可从 640×360、10 fps 和小延迟开始。

## 隐私遮罩

`privacy_masks` 每路最多 8 个矩形，坐标使用原始输入百分比，宽度和高度需要显式填写且为正。重复引用同一摄像机时，其所有画格必须使用相同的遮罩列表。先遮罩，再裁剪、旋转、缩放和叠放。遮罩边界向外取整以覆盖色度采样边界。转换或编码失败时，拼接输出停止并重试。给某个已存在的 GB 或 RTSP 输出绑定的滤镜只作用于该输出，拼接需要自己的遮罩配置。

## 本机验收

- `TestPictureInPictureMasksBeforeSharedCrop` 解码实际 H.264 输出，检查自由布局位置、遮罩覆盖和连续变化。
- `TestDelayedCompositePlaysEarlierPicturesOnSharedTimeline` 逐帧将实时格和一秒延迟格匹配到原始 B 帧样本，检查 PTS 与订阅、工作进程回收。
- `TestDelayBufferSharesPayloadAndBoundsResourceUse` 检查多延迟游标共享 AU 缓冲、按时释放及字节与帧数上限。
- `TestCompositeFreeLayoutDelayAndSharedMasks` 检查配置解析和非法画布、延迟、遮罩组合的拒绝。

真实接收端、主备切换中的画中画、4K 峰值容量和 Windows 工作集需单独验证。
