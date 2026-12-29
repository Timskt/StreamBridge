# Web 物理云台与光学控制

Standard 版可从实时控制台操作直接来源的 ONVIF 摄像机。数字视角使用浏览器或网关裁剪。物理云台会改变同一摄像机的所有直播和录像，进入物理模式时需要在工作台确认。编辑账号才可调用接口。普通场景、工作流、只读账号、集成账号和观察员没有物理控制入口。

## 启用

在来源的 ONVIF 设置中开启 Web 物理控制，保存后应用。配置文件使用 `sources[].onvif.web_control`，默认关闭。已有 GB28181 PTZ 配置可继续使用。开启 Web 物理控制的来源需要独占 ONVIF 设备地址。重复配置同一主机和端口的其他活跃来源会导致校验失败。

```yaml
sources:
  - id: camera
    # 其余来源字段按现有配置填写
    onvif:
      endpoint: http://camera/onvif/device_service
      username: ${ONVIF_USERNAME}
      password: ${ONVIF_PASSWORD}
      profile_token: ""
      web_control: true
```

设备需启用 ONVIF 并提供独立账号。可用服务须和配置地址同主机、同协议和同端口。`profile_token` 可指定设备的媒体配置，未填写时优先使用带 PTZ 的配置，其次使用带视频源的 Imaging 配置。应用涉及设备变更的配置会退役旧控制器并停止其尚未确认的运动。Lite 和 Lite-Web 省略物理控制模块。

## 设备能力与操作

| 操作 | 设备条件 | 请求及结束方式 |
| --- | --- | --- |
| 水平、垂直、变焦 | 对应连续运动空间有效，设备原生超时支持 1 秒以内 | 按住移动，松开 Stop。原生超时和网关看门狗同时生效。 |
| 原生坐标 | 选定媒体配置有 PTZ 服务并提供状态 | 只读显示设备报告的各轴数值，缺失的轴不显示。 |
| 光学预置位 | 设备 PTZ 节点报告可用预置位容量，所选 token 来自该配置的查询结果 | 先读取列表再选择。查询最多返回 64 个，拒绝重复 token 或超出上限的响应。`GotoPreset` 前确认 PTZ `Stop`，最多 2 秒后发 Stop。 |
| 绝对聚焦 | 设备支持 Imaging，选定视频源处于手动聚焦，报告两个有限位置边界 | 填写设备原生位置。先确认 Imaging `Stop`，发送一次绝对位置，最多 2 秒后发 Stop。 |
| 光圈 | 设备支持 Imaging，选定视频源处于手动曝光，报告光圈范围 | 填写设备原生数值。发送手动曝光的光圈字段及 `ForcePersistence=false`，响应表示接单。 |

预置位和聚焦的 ONVIF 操作本身不带超时参数。2 秒是网关开始尝试 Stop 的上限，从发送运动前开始计时。到位时间取决于设备与距离，长行程可能尚未完成。成功响应仅表示设备确认接单。失联时，设备可能无法接收 Stop。看门狗最多再尝试两次，控制器关闭会做最后一次有界停止。手动聚焦和手动曝光在写入前重新读取。摄像机侧同时被其他控制系统修改时，ONVIF 没有原子检查并写入操作。

Web 与现有 SIP 控制共享互斥权。浏览器只在本次手势或一次光学动作期间保留短租约。切换来源、停止、取消、退役和租约到期都通过同一控制器处理。发送错误后的运动仍可能已经到达设备。网关先用独立上下文向对应服务发 Stop，失败时隔离新运动，后续接管须重新确认停止。一次光学移动后可立即停止，也可等待租约自动释放。GB28181 `DeviceControl` 继续支持方向、变焦与停止，光学预置位、聚焦和光圈的 GB 命令返回不支持。

## 接口

所有操作使用同源 `POST /api/ptz`、编辑账号和 `application/json`，请求上限 2048 字节。每次请求带 `source` 和 `action`。除表中列出的字段外，其他字段、重复字段、`null` 和大小写变体均被拒绝。

| `action` | 其余请求字段 | 响应 |
| --- | --- | --- |
| `capabilities` | 无 | `pan_tilt`、`zoom`、`presets` 为布尔值，适用时有 `focus_absolute`、`iris` 各含 `min` 与 `max` |
| `position` | 无 | 可用的 `pan`、`tilt`、`zoom` 原生坐标 |
| `presets` | 无 | `{"presets":[{"token":"entrance","name":"入口"}]}` |
| `acquire` | 无 | `lease`、`expires_in_ms`、`min_interval_ms` |
| `move` | `lease` 及至少一个 `pan`、`tilt`、`zoom` | 更新后的租约。各速度轴在 −1 至 1 之间，至少一轴非零。 |
| `goto_preset` | `lease`、`preset` | 更新后的租约。`preset` 取自设备列表。 |
| `focus`、`iris` | `lease`、有限数字 `value` | 更新后的租约。`0` 在设备允许的范围内是有效值。 |
| `stop`、`release` | `lease` | `{"ok":true}`，`stop` 保留未过期租约，`release` 释放。 |

初次进入物理模式先读 `capabilities`。读取设备保存的预置位可以发送 `{"source":"camera","action":"presets"}`。调用方应显式结束已完成的动作。成功动作将租约延长约 2 秒。租约令牌仅在内存中短时保留。409 表示租约冲突、租约失效或设备没有该能力，422 表示参数不在范围或预置位无法匹配，429 表示操作过快，502 表示设备未确认。重新进入物理模式后可读回能力，设备临时切换到自动聚焦或自动曝光时，相应请求会被拒绝。

## 资源与验收

控制器按需向设备查询。启用但空闲时不轮询，不分配帧缓存，不启动 FFmpeg 或媒体处理 worker。每相机一个活动租约和一个设备看门狗，两个计时器只在操作期存在。写操作共用每相机至少 250 ms 的间隔。单次 Web 写入含相关检查最多 750 ms，预置位读取最多 3 秒，每相机最多每秒发起一次。光学能力短时缓存，预置位缓存最多 64 条。SOAP 响应读取限制为 4 MiB，设备服务使用同一 HTTP 连接池，控制器关闭时释放空闲连接。

本机回环覆盖 ONVIF 光学能力和范围，HTTP Digest 与 WS-Security UsernameToken，正确的媒体配置及视频源，中文预置位名与 token 转义，零值聚焦及光圈，故障返错与遮蔽细节，Stop 预检与独立看门狗，停止失败后的租约隔离和退役取消。HTTP 走真实网关路由验证同源编辑账号、受限角色拒绝、格式校验、查询无设备改动、租约续期与释放。相关测试位于 `internal/control/onvif/optical_test.go`、`internal/control/webptz_test.go`、`internal/editor/webptz_test.go`。

```sh
go test -race -count=3 -run 'Test(PhysicalPTZ|ONVIF|WebPTZ|ParseDeviceControl|DecodePTZCmd)' ./internal/{config,control,control/onvif,editor,gb28181}
go test -race -tags=lite -run 'Test(PhysicalPTZ|ONVIF|WebPTZ)' ./internal/{config,control,control/onvif,editor}
go test -race -tags=liteweb -run 'Test(PhysicalPTZ|ONVIF|WebPTZ)' ./internal/{config,control,control/onvif,editor}
```

真实镜头到位、设备断网后的实物停止和物理动作对持续直播的影响属于现场验收，须另外安排。工作台和 Windows 交付情况另见 [持续路线与验收清单](roadmap-and-acceptance.md)。
