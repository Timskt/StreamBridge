# 虚拟通道

虚拟通道从同一 RTSP 来源裁剪出独立逻辑画面。每个来源只建立一条 RTSP 输入，虚拟通道按需建立媒体变体。未配置输出或录制时不产生额外录制写盘成本。每个活动 GB、RTSP 或录像订阅会增加对应分支和受限队列成本。复杂滤镜可能启动 FFmpeg 编码分支，单纯创建配置不会复制摄像机连接。

## 配置

```yaml
sources:
  - id: camera-main
    url: ${CAMERA_RTSP_URL}
    rtsp_transport: tcp
    virtual_channels:
      - id: entrance-detail
        name: 入口细节
        channel_id: ${CAMERA_DETAIL_CHANNEL_ID}
        x: 640
        y: 180
        width: 640
        height: 360
        output_width: 640
        output_height: 360
        recording:
          directory: ${STREAMBRIDGE_RECORDINGS}
          loop_segment_seconds: 0
          pre_event_seconds: 5
          post_event_seconds: 20
          ring_max_mib: 32
          max_mib: 512
          max_files: 16
        targets: []
```

`x`、`y`、`width` 和 `height` 是输入画面像素坐标。裁剪区域必须位于来源画面中，输出尺寸可省略。`filter` 可引用已有模板，裁剪会先于模板图层处理，最终输出尺寸在滤镜分支中应用。`channel_id` 用于 GB Catalog 标识，配置为设备域内唯一值。目录应是服务账号可写的绝对路径，秘密与本地地址通过环境变量注入。

虚拟通道可以配置独立 GB `targets`、RTSP `rtsp_outputs` 和 `recording`。GB 输出可以有两种方式。给虚拟通道直接配置 `targets` 会建立独立注册和绑定。主来源的 GB target 可以通过 `virtual_channels: [entrance-detail]` 将虚拟通道列入该注册的 Catalog，注册身份仍是主来源 target。两种配置共用来源级 RTSP 输入。

录像配置为空表示该通道不录像。设置 `loop_segment_seconds` 创建循环分段录像，设置 `post_event_seconds` 启用事件录像。非零 `pre_event_seconds` 与 `ring_max_mib` 为事件录制提供有界的前录缓存。调用 `TriggerRecording` 时可用 `camera-main#entrance-detail` 选择虚拟通道。录像状态以同一标识出现在认证的 `/api/status` `recordings` 对象中。

## 运行时更新

添加或移除虚拟通道、启用或关闭该通道录像，会在配置应用时创建或回收对应 variant 和 Recorder。修改正在使用的录像目录、分段、事件窗口或容量参数需要重启，以保证旧任务完成关闭且新参数不会与旧文件写入竞态。修改来源输入配置时，已有的来源级或虚拟通道活动录制要求重启。

滤镜方案改变会复用虚拟输出 Fanout，并在新随机访问帧边界恢复输出。已存在的 GB Dialog 是否可持续播放取决于具体变更是否需要新协商，工作台状态与日志应作为实测依据。来源裁剪参数改变涉及新编码内容，平台播放连续性需要通过接收端回归确认。

认证 `GET /api/virtual-channels` 返回来源、通道几何、媒体活动状态、录像开关及目标注册状态。每行能力按该来源实际配置计算。共享注册 target 通过 `virtual_channels` 与对应通道关联。`independent_gb_catalog` 与 `independent_targets` 表示存在配置到该行虚拟通道的 GB target，`independent_recording` 表示该来源至少配置一个可用的虚拟通道录像；Lite 版本不支持此配置。

隐私图层引用的滤镜错误时，输出分支停止或输出安全占位，不回落到未遮挡原画。虚拟通道不会调用物理 ONVIF PTZ。Standard 工作台的数字视角页可选择虚拟通道，场景命令用 `source#channel` 标识并只进入该通道的滤镜 rendition。若通道尚未绑定模板，可在工作台复制含裁剪 DirectorScene 的模板并只为当前通道设置 `filter`，保存并应用后再调用。相同通道上的多个 RTSP/GB 输出仍共享该通道 rendition。数字预置位不会把一个通道再拆成每个下游接收端各自独立的滤镜分支。

## 本机验证

配置校验覆盖尺寸、重复 ID、GB 身份及滤镜引用。GB 测试使用本机 UDP fake peer 校验共享 Catalog、独立通道点播、目标状态和媒体分支，不证明任何现场平台兼容性。录像测试使用本地临时目录；输入用本机 RTSP fixture 时，可观察同一输入的 crop variant、事件触发、完成文件和关闭清理。

## 监看账号

按画面授权时，在监看账号的 streams 中填写 source#channel。查询字符串中的 # 编码为 %23。该授权独立于源原画和同源其他通道。
