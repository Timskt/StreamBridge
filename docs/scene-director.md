# 场景导演

场景导演负责在一个源和一个共享滤镜模板上管理常驻与临时滤镜图层。当前临时模式复用摄像机画面，视频文件素材插播仍未实现。导演图层追加到共享滤镜分支，同一源与模板的所有目标共用一次拉流、滤镜编码和输出扇出。

本文件记录当前代码状态、已确认的配置与接口合同、后续实现步骤和验收证据。设计要求与已实现能力分开记录。没有本机测试、浏览器测试或现场证据的项目不会标记为已完成。

## 当前状态

截至本文件更新时，仓库已有 `Filter.Scenes`。它由 `schedule` 和 `layers` 组成，`FilterPlan.At` 会在时间窗口命中时把场景图层追加到永久图层后面。`internal/config/scene_test.go` 覆盖了时间表命中、图层顺序、JSON round-trip 和图层上限。这个能力不包含实时导演动作，也不等同于 `director_scenes`。

仓库已有检测框 TTL 和动态文字素材更新。它们分别由现有检测框接口和 overlay 更新路径处理，不能作为场景导演 API 的实现证据。阶段一导演代码已经提供独立仲裁、应用分支和编辑器路由。

Filter.director_scenes、POST /api/director、导演运行时仲裁器、导演图层工作台和共享滤镜分支已经接入阶段一实现。配置、API、应用层和编辑器 focused 标准/race 测试已通过。可选 MQTT 命令和基于运行告警的 fault 场景触发也已接入。

## 配置合同

每个滤镜可声明 `director_scenes`。每个条目至少包含下列字段。

```yaml
filters:
  - id: main
    layers:
      - type: mask
        full_frame: true
    director_scenes:
      - id: alert
        name: 告警
        layers:
          - type: text
            text: ALERT
            x_percent: 50
            y_percent: 10
        audio: camera
        priority: 100
        cooldown_ms: 30000
        debounce_ms: 500
```

字段约束如下。

| 字段 | 约束 | 说明 |
| --- | --- | --- |
| `id` | 使用现有安全标识规则且在同一滤镜内唯一 | 作为触发、状态和历史记录的稳定引用 |
| `name` | UTF-8 显示名称 | 不能替代稳定的 `id` |
| layers | 导演场景的滤镜图层集合 | 追加到共享滤镜分支，源视频持续来自摄像机 |
| `audio` | 必须为 `camera` 或 `mute` | `camera` 选择摄像机音频，`mute` 选择静音 |
| `priority` | `-1000` 至 `1000` | 数值越高优先级越高，平级仲裁继续比较激活时间和 action ID |
| `cooldown_ms` | `0` 至 `600000` | 场景结束或取消后禁止再次触发的时间 |
| `debounce_ms` | `0` 至 `60000` | 相同触发在合并前必须稳定的时间 |\n| `trigger_alerts` | 允许的运行告警原因列表 | 选中后由已有状态采样自动触发 fault 场景，告警清除后取消。支持 `input_retry`、`input_stalled`、`keyframe_wait`、`packet_loss`、`queue_overflow`、`registration_retry`、`first_frame_wait` 和 `output_stalled` |

`layers` 初期复用已有安全图层校验。临时场景不得放宽文件名、坐标、尺寸、透明度、隐私遮罩或资产目录规则。后续时间轴扩展会在同一安全边界内增加相对归一化画布参数，不改变基线隐私策略。

配置加载、YAML 编辑、API 保存和 Web 草稿必须使用同一份校验规则。保存前要完成 dry-run 校验，失败时保留原配置。环境变量占位符和秘密引用必须按现有工作台规则保留，任何状态、历史和导出内容不得回显凭据。

## 实时 API 合同

导演动作使用认证同源的 POST /api/director。trigger 需要源、滤镜、1–128 字节安全 ASCII id、已配置的 scene、mode 和模式约束的 ttl_seconds。set 持续到下次 set 或取消。insert 是复用摄像机画面的临时滤镜场景，到期后重新仲裁并恢复较低优先级场景。overlay 与主场景并行追加图层。fault 使用配置好的优先级，持续到 TTL 到期或取消。cancel 只接受 id，renew 接受 id 和 1–3600 秒 TTL。Web 生成 web- 激活 ID，并在响应不确定时复用同一 ID。状态返回 active、pending、overlays、next_change 和最多 32 条进程内事件。错误正文不包含请求 ID 或凭据。

| 动作 | 预期作用 | 当前状态 |
| --- | --- | --- |
| `status` | 查看活动场景、剩余 TTL、仲裁结果、等待原因和故障状态 | 已接入应用与编辑器路由，包级测试通过，浏览器 HTTP 冒烟待补 |
| trigger | 创建或更新一次场景激活 | 已接入应用、编辑器路由和可选 MQTT 入口，本地 API 与 fake broker 测试通过 |
| cancel | 取消指定活动并重新仲裁 | 已接入应用与编辑器路由，标准测试和 UI fake API 冒烟通过 |
| renew | 在上限内替换活动实例 TTL | 已接入应用与编辑器路由，标准测试和 UI fake API 冒烟通过 |

动作处理要使用单调时钟计算 TTL、debounce、cooldown 和 timeline 播放时间。墙上时钟跳变不能延长活动场景或使场景提前结束。重启后的历史可以保留审计信息，但不能假定内存中的活动场景跨进程继续运行，除非后续实现明确提供持久化恢复。

## 运行时实现与计划

阶段一由应用层为每个源和滤镜模板建立一个共享导演状态。导演图层在基线图层之后合成，永久隐私遮罩仍然具有最终保护优先级。`variant.effectiveSpec` 组合基线、检测框和当前导演图层，重启当前滤镜生产者时保留原有 fanout 分支。应用测试已核对场景切换、恢复、分支对象保持以及 FFmpeg 编解码后的遮罩像素。运行中的场景编辑会保留激活 ID 和 TTL，名称等元数据编辑不会重启媒体 worker，图层编辑会在同一分支等待新的关键帧应用。真实 Chrome/本地后端集成通过解码像素核对隐私遮罩、场景输出、保存热更新、renew、cancel、TTL 恢复及导航释放 MJPEG 预览。同期 RTSP 假输出有 111 个已解码访问单元、111 个不同内容，最大观测帧间隔 605 ms。每个输出目标继续复用同一源和模板分支。

仲裁器需要对下列规则给出可重复结果。

- 优先级决定互斥场景的选择，数值较高者胜出。
- 同一优先级先比较 `ActivatedAt`，较新的激活胜出。激活时间也相同时按 action ID 的字典序比较，字典序较大的 action ID 胜出。
- Active 和 overlay 列表按优先级、激活时间、action ID 升序排列。overlay 按这个顺序从低到高绘制。
- debounce 采用 trailing quiet interval。每次相同 pending action 的重复触发都会把 ready 时间推迟到最后一次触发后的 debounce 间隔。
- TTL 从 debounce 到期并实际激活的 ready 时间开始计时。
- cooldown 从实际激活时间开始计时，结束或取消后的再次触发受冷却截止时间约束。
- cancel 立即撤销对应请求，恢复动作由仲裁结果和关键帧边界决定。
- renew 只能延长仍然有效的请求，且受 TTL 上限限制。
- TTL 到期使用单调时间结束场景，不能留下悬挂图层或计时器。
- fault 进入安全失败状态，隐私遮罩失败时禁止输出未遮挡原画。

切换应尽量保持现有会话、音视频时间线和下游订阅。编码图层或音频策略变化需要等可解码关键帧再发布。目标队列仍按字节、帧数和年龄分别有界，慢目标不能阻塞快目标。

## 完整用户范围

下表保留完整需求，即使某项尚未进入当前迭代。状态只根据代码、自动化测试、浏览器证据或现场证据更新。

| 能力 | 当前状态 | 证据 | 后续验收 |
| --- | --- | --- | --- |
| `director_scenes` 字段和边界校验 | 阶段一已实现 | `internal/config/director_test.go` 覆盖 YAML/JSON round-trip、ID 唯一性、音频枚举、优先级、时限、图层和总量边界。focused config 标准与竞态测试通过 | 验证实际部署配置和现场编辑流程 |
| `POST /api/director` 的 status、trigger、cancel、renew | 阶段一已接入 | `internal/editor/director.go` 和 `internal/app/director.go` 已接入认证同源 JSON 路由。focused app/editor 标准与竞态测试通过 | 浏览器 HTTP 冒烟、现场认证和状态页面待核对 |
| set、insert、overlay、fault 模式与 TTL | 阶段一已实现 | `internal/automation/director_test.go` 和 `internal/app/director_test.go` 覆盖仲裁、到期、取消、续期、debounce、cooldown 和故障状态。排序语义见上文 | 真实输出和长时间触发仍待核对 |
| 基线图层上的临时场景叠加 | 阶段一已实现 | 应用测试核对基线遮罩、camera/mute、恢复、共享 output fanout 对象和 FFmpeg 编解码像素。`TestReloadHotSwitchesPrivacyMaskForActivePlayback` 覆盖活动点播中热切换、场景遮罩和取消恢复 | 需要浏览器实际视频像素和关键帧连续性证据 |
| 媒体库导入 | 未实现 | 无导演媒体库证据 | 仅允许受控只读资产，验证格式、文件大小、时长、FPS 和码率 |
| 临时图片或视频全屏插入并恢复 | 未实现 | 无连续出帧证据 | 验证进入、恢复、关键帧、音画连续和故障占位 |
| 相对归一化画布与时间轴 | 未实现 | 无时间轴实现证据 | 验证 `x`、`y`、`scale`、`crop`、`rotate`、`opacity`、`ease`、`loops` 和单调时间 |
| HTTP API、MQTT、受限脚本和调度触发 | API 与可选 MQTT 已接入，脚本/定时/条件尚未实现 | 应用和编辑器 API 覆盖动作，mqttclient fake broker 覆盖命令校验、过滤、分发和回调错误 | 验证来源权限、限频、重试、去重、审计和资源上限 |
| 确定性优先级、cooldown、debounce、cancel、renew、fault | 阶段一已实现 | automation focused 标准与竞态测试通过，覆盖精确排序、trailing debounce、ready 起算 TTL 和激活起算 cooldown | 真实网络和现场时序仍待核对 |
| 显式音频 camera、mute、素材和混音 | 阶段一支持 camera/mute | app 测试覆盖 camera 和 mute 对滤镜 `Mute` 的选择。素材与混音未接入 | 需要真实接收端音画同步证据 |
| 共享解码、共享编码和资源预算 | 阶段一复用现有共享分支，预算证据待补 | 应用测试核对同一 variant 的 output fanout 保持。尚无导演专项 CPU、RSS/PrivateBytes、Go heap、FFmpeg 样本 | 现场和长测待核对。记录 CPU、RSS/PrivateBytes、Go heap、FFmpeg、延迟、首帧和空闲释放 |
| 隐私 fail-closed | 基线规则已接入，导演故障注入待补 | 配置和应用路径保留永久 mask，尚无导演故障输出像素证据 | 现场未验证 | 遮罩失败时停止或输出安全占位，严禁回退原画 |
| Web 场景工作区 | 阶段一已接入，动画关键帧时间轴未实现 | Playwright/Chrome fake API 冒烟覆盖四种模式、同 ID 重试、取消、续期、15 种图层属性、目标分配、保存应用、变化 MJPEG、390px 窄屏、键盘和读流回收 | 真实网关 API 和输出解码仍需核验 |
| 向导与专家编辑模式 | 未实现 | 当前页面为统一场景编辑器，未提供两种编辑模式 | 待设计和浏览器验收 | 普通用户选择模板和专家用户编辑完整参数 |
| 草稿、校验、模拟、应用和撤销状态 | 阶段一部分已实现 | Web 提供保存草稿、保存并应用、配置校验、运行状态、撤销和重做。独立模拟状态和完整历史仍待补 | 验证状态区分、失败恢复、版本差异和无媒体重连的应用范围 |
| TTL、历史和运行状态展示 | 阶段一已接入运行状态与事件记录 | API status 返回 active、pending、overlays、next change 和脱敏 events。长期历史和跨重启恢复未实现 | 现场页面和重启行为待核对 | 验证剩余 TTL、仲裁原因、故障、版本和审计脱敏 |

当前没有导演功能的现场部署或真实摄像机互操作结论。任何现场状态都必须在实际部署、版本和测试证据可追溯后单独填写。

## 测试矩阵

实现完成后至少需要以下本机证据。

1. 配置校验覆盖合法边界、越界、重复 ID、未知音频值、非法资产和隐私图层覆盖。
2. API 测试覆盖认证、CSRF 或同源约束、四个动作、四种模式、TTL 边界、并发请求和历史脱敏。
3. 固定单调时钟测试覆盖优先级、平级顺序、debounce、cooldown、cancel、renew、fault 和到期清理。
4. 媒体测试使用受控图片和视频，核对实际像素、关键帧、PTS/DTS、音频选择、恢复和安全占位。
5. 共享资源测试证明同一源和模板只拉流、解码和编码一次，并记录每个目标的队列与资源预算。
6. Web 测试覆盖预览、属性、时间轴、向导和专家模式，桌面与移动视口均检查键盘、焦点、响应式布局和错误状态。
7. 长测覆盖重复触发、快速取消和续期、弱网、断开重连、空闲释放、内存趋势、句柄和 goroutine。

媒体库、图片/视频素材插播、动画关键帧时间轴、定时/条件/脚本触发、向导与专家模式、长时间资源样本和现场部署仍保持待验证状态。fake UI 冒烟使用合成 MJPEG，另有真实 Go API 与本地动态 H.264 RTSP 集成测试通过。没有连接真实摄像机或 GB 平台。所有结果应写明使用的 commit 或工作树、测试命令、输入类型、资源样本和限制，不能用接口返回成功或单个首帧替代持续视频和音画验收。
