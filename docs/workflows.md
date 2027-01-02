# 工作流编排

Standard 版工作台的「工作流」页提供动作表单和工作流编排。编排可以处理手动输入、HTTP JSON 事件、周期、日历和网关告警。运行网关时加 `--web` 才会启动已启用的自动触发。独立 `edit` 可以编辑、模拟、回放、测试手动和 HTTP 输入。实际录像或场景动作依赖运行中的网关。

1. 新建工作流，填写稳定 ID 和名称，选择入口步骤。工作台创建的草稿保存后默认为暂停。
2. 添加动作、脚本或条件。在「执行路径」拖动出口到目标节点，也可以依次按出口按钮和目标标题，或用步骤卡片中的下拉菜单连接。按 Escape 取消连线。条件根据事件字段分别选择成立和不成立的去向，选择「结束」可结束当前分支。
3. 将样本事件填入 JSON 框，点击「模拟执行」。在结果中展开经过的步骤，查看条件读取值、脚本或滞回计算结果、动作校验参数和下一步。点击「查看步骤属性」可跳到对应节点。暂停的工作流和未保存的草稿也可反复模拟。
4. 保存后点击「启用」。可以从工作台执行已保存版本，或者用认证的 HTTP 客户端调用事件入口。
5. 点击「刷新记录」查看事件 ID、版本、执行来源、排队时间、动作尝试次数与结果。「搜索工作流或事件 ID」在最近 128 条记录中按片段匹配，不区分大小写，可同时按来源和结果筛选。刷新保留筛选条件及仍可用的回放结果。P95 按已保留记录的实际执行耗时计算，排队时长另列。选择「版本历史与恢复」可先核对历史版本和恢复影响。

## 操作与文件交换

桌面端左侧为节点库，中间为画布，右侧为选中节点的属性。长属性和画布分别滚动，焦点在属性区时可用 Home、End 和翻页键。「调试与执行记录」集中显示样本输入、输出、模拟轨迹和执行历史，可折叠。刷新记录会保留仍在历史中的回放结果。样本到期或淘汰后，执行摘要仍可查看。宽度不超过 850 像素时，通过「画布」「属性」「调试」切换，保留选择和草稿。窄屏及高度小于 680 像素的窗口用页面滚动查看长属性和记录，画布可独立平移。拖动节点标题可移动节点，方向键每次移动 4 像素，配合 Shift 移动 16 像素。可缩放至 50%–160%，或用「自动排列」恢复按执行路径排布。

在节点库可按中文名称或动作标识（例如 `set_variable`）搜索，选择后会打开该节点的属性。选择已有路径节点后也可在属性区编辑。节点的「更多」、右键和 Shift+F10 打开相同菜单，可单步调试、复制或调整出口。动作可选整个事件或固定参数，写入变量还可用 JSON 指针映射。专家 JSON 保留复杂参数和大整数。固定值语法错误会保留在草稿中，修正后才能模拟、导出和保存。

在节点库点击「复用已保存步骤」，选择另一张工作流及一个步骤。对话框会说明复制参数、复制内联脚本正文或保留现有脚本引用。复制后分配新 ID 并清除出口，可先在属性区执行「单步调试」，再在画布重新连线、模拟并保存。复制可撤销，来源流程保持原样。引用步骤会随来源脚本后续发布更新。可能造成脚本自引用的选项不可用，每图最多四个内联或引用脚本步骤。复制后使用常规工作流 YAML 或图 API 保存。

「撤销」「重做」覆盖节点属性、连线、移动和自动排列。连续输入同一字段按一次编辑处理，拖动整个过程也记一次。打开的工作流草稿在浏览器内最多保留 20 次编辑、合计 512 Ki 个 UTF-16 代码单元。切换工作流、提交或导入后从新基线开始。焦点在画布上时可用 Ctrl/⌘+Z 和 Ctrl/⌘+Shift+Z，输入框继续使用浏览器自身的文本撤销。

「导出 YAML」保存单张工作流。可选字段 `positions` 以现有节点 ID 为键，值为含整数 `x`、`y` 的对象，取值 0–4096。坐标随版本保存，仅影响画布。导入时读取一个最多 64 KiB、深度最多 24 的文档，拒绝重复键、锚点、别名和自定义标签。先检查 ID，冲突时改用新 ID，再模拟和保存。导入的图默认暂停，需手动启用。主配置文件的自动重载独立于工作流版本库。文件可能包含业务数据，请按工作流权限保管。

「下载整组」保存实例当前的工作流定义和画布坐标，副本中的图统一暂停。文件格式为 `schema: streambridge-workflows/v1` 和 `graphs` 数组。另一个实例可用「导入整组」选择该文件。预检显示新增、变更、移除、未变的 ID。应用会原子替换整个集合、保留上一版本供恢复，并取消旧图尚在防抖窗口内的事件。已经开始的动作沿用接收时的版本完成。空数组会清空集合。取消确认或预检会保留当前草稿，应用成功后按新版本回读。若其他管理员同时编辑，点击「重新读取并预检」，重新逐项核对差异后再应用。

整组 YAML 上限为 2 MiB，仍受 8 个工作流及 1 MiB 定义存储限制。新集合与待保留的上一版本合计超限时，预检会拒绝。文件仅包含图定义，固定业务值和脚本仍在文件中。导入不随网关 YAML `--watch` 自动生效，变量快照、执行记录、账号、访问令牌和媒体配置需要各自的导入或备份流程。

变量中心可按命名空间搜索。列表显示类型、值摘要和 TTL，选中一行后可查看精确值、修订、到期时间和编辑草稿。「关联工作流与绑定」可打开已保存节点，固定变量更新标记为「写入」，阈值滞回状态标记为「读写」。根据事件内容决定变量名的动作没有固定引用。普通条件和脚本读取事件字段。近期数值样本绘为趋势，活动记录随有界历史到期。桌面端列表、长详情和变更记录分别滚动。观察模式下，变更记录停在顶部时显示新记录，向下阅读时保留仍在历史中的可见行和键盘焦点。窄屏通过「列表」「详情」「历史」切换，从详情返回时聚焦选中行。修改已有变量默认核对版本。版本冲突时保留草稿，对照最新值再决定是否重新编辑。观察更新按需开启，离开页面会停止请求。

观察遇到短暂网络错误、限流或服务暂不可用时，按 1、2、4、8 秒重试。恢复后从当前命名空间最后确认的游标续读，保留草稿、筛选和仍在历史中的可见行。四次尝试均失败后，点击「观察变更」仍从本页已确认的游标重连。历史过期或容量淘汰会移除相应旧行。实例重启或超过保留范围时，工作台显示记录缺口和当前可用历史。切换命名空间或锁定会取消等待中的观察、重试和手动历史读取。重新进入变量中心后按当前命名空间重新取快照。

列表或选中值单独读取失败时，工作台显示读取状态并对该读请求有限重试。选中值暂时保留时标明是上次读取的值。POST 回包丢失、截断或不完整时，工作台保留草稿，重新读取当前值、列表和历史。提交中收到的其他更新会在响应后核对当前修订。计数、删除、CAS 和留存设置不会被浏览器自动重发。集成方在超时或断开后也应先读回结果再决定是否重试非幂等操作。

编辑端同源 `GET /api/variables?view=changes&namespace=web` 返回 `epoch`、`cursor`、`pruned`、`gap`、`reset`、`changes` 和 `history_persistent`。续读传回原 `epoch` 和 `after=<cursor>`，可加 `wait=1` 等待最多八秒。`cursor`、`pruned` 及每条记录的 `sequence` 均为十进制字符串。删除缓存中序号不高于 `pruned` 的记录。`reset` 表示实例或游标已重置，客户端用返回的记录替换该命名空间的缓存。工作台确认同一命名空间的记录顺序连续且末条与响应游标吻合，收到缺行或错序的响应时从旧游标重试。每次重启使用新 `epoch`，启用历史留存的命名空间还会返回仍有效的归档记录。所有命名空间共享最多 128 条、128 KiB 及 24 小时的历史保留限制。

留存开关变化会唤醒当前命名空间的观察。使用 `wait=1` 时可同时传入上次读取的 `history_persistent=true` 或 `history_persistent=false`。如果两次观察之间只改了留存设置，服务端会立即返回当前设置，数据游标保持原值。服务端最多八个等待中的请求。

本机 Chrome 桌面及 390 px 布局使用 `scripts/variables-smoke.cjs` 验证响应中断、503、游标精度、重试上限、重启后的历史缺口和取消等待。`scripts/workflow-smoke.cjs` 在本机网关验证复制步骤、保留大整数、清除出口、重新连线、撤销重做、模拟及保存。`scripts/script-studio-smoke.cjs` 验证复制时拒绝脚本自引用。

## 示例和脚本

### 脚本工作室

Standard 工作台在「自动化 → 脚本工作室」集中编辑已有工作流中的脚本，也可从四个表达式模板创建工作流。桌面左栏选择脚本、查看引用方及导入或导出 UTF-8 正文，中间有行号、光标位置、语法高亮、中文参数帮助、Ctrl+空格补全和错误定位，右栏有运行范围和隔离调试。导入正文上限 2048 字节。窄屏用「编辑」「脚本库」「调试」「历史」切换，可点「表达式补全」。草稿、光标、选择范围和滚动位置在同一次登录内跨页面保留，锁定页面或刷新浏览器后清除。

「单步调试」从所选脚本开始。调试下游脚本时，样本需具备上一步的输出形状。「全图模拟」从入口开始，检查动作参数和实际执行路径。两种方式都可使用指定的 UTC 模拟时间，且不会执行正式动作。桌面端长脚本编辑区、隔离调试区和执行记录可分别滚动，窄屏或较矮的窗口沿页面查看。已执行事件若启用了回放保留，可用原图版本和原时间隔离回放。刷新时，仍在历史中的条目保留展开状态和已产生的回放结果。

历史可按脚本比较修改行。「只载入此脚本到草稿」仅替换当前正文，确认后再发布。「恢复版本」与工作流页的「恢复所选版本」共用整组恢复预检。确认前会显示当前和目标版本号、新增、变更、移除及未变的图，以及将启用、保持暂停或因引用脚本改变而改变行为的图。取消保留草稿。确认后，网关在提交时重新检查当前版本。若另一次保存已生效，保留草稿和已保存的定义，重新核对版本后再预检。成功恢复会生成一个新版本。工作台编辑账号可同源调用 `GET /api/workflow/graphs?script_revision=<revision>&workflow=<id>&step=<step>`，每次只读取指定版本的单个内联脚本，常规版本列表仅包含摘要。

可先保存暂停状态的新脚本，再单独启用。「复制为新脚本」复制正文和样本到暂停的草稿。新建时可将 `/label` 映射为固定命名空间和键的可过期字符串。修改运行中脚本时，新事件使用新版本，已开始的动作沿用原版本。若有启用的工作流引用当前脚本，发布前会列出受影响的引用方，即使当前脚本所在工作流已暂停。并发修改引发版本冲突时保留草稿，由编辑者核对新版本。脚本工作室和工作流画布共用版本、权限、历史和运行引擎。

本机 Chrome 的 `scripts/workflow-smoke.cjs` 和 `scripts/script-studio-smoke.cjs` 在 1366×900 及 390×844 验证了鼠标与触屏编辑、连线和移动撤销、无效 JSON 草稿、脚本复制和文件交换、版本对比及仅载入正文。`TestWorkflowScriptRevisionIsScopedAndReadOnly` 用 race 验证指定历史源码的查询范围、认证、同源和只读行为。

选择「温度看板示例」，输入工作流 ID，保留默认样本 `{"temperature":31.26}`。第一步「单步调试」会显示三个计算字段。模拟通过后保存、启用并执行，在「变量中心」查看 `web` 下的 `display.temperature`。示例写入「高温 31.3 °C」，有效期 60 秒。需要在视频上显示时，将文字图层的数据源绑定为 `web:display.temperature`。将示例动作的 `namespace` 改为 `business` 时，也应将图层数据源改为 `business:display.temperature`。脚本编辑器还提供读数时效、识别事件筛选和能耗单位换算模板。

    temperature = round(read("/temperature"), 1)
    hot = temperature >= 30
    label = choose(hot, "高温 ", "正常 ") + text(temperature) + " °C"

每行定义一个唯一字段，可引用前面定义的字段。空行和以 # 开头的注释行跳过。输出对象替换事件，后续动作可将 `value_path` 设为 `/label`。支持 JSON 标量、括号、四则运算、字符串相加、相等和数值比较、布尔取反及短路与或。函数与错误定位在步骤中显示。

| 表达式 | 规则 |
| --- | --- |
| `read("/a/0")` | 读取 JSON 指针指向的标量，缺失或类型不符时终止 |
| `exists("/a")` | 判断字段是否存在，显式 null 算存在 |
| `fresh("/at",60)` | 整数 Unix 秒不晚于事件接收时间且相差小于 60 秒。时效范围 1–86400 秒 |
| `choose(条件, 成立值, 否则值)` | 仅计算选中分支 |
| `round(数值, 位数)` | 按 0–9 位小数四舍五入 |
| `text(标量)` | 转换成文字。数字输出和字符串转换最多保留 9 位小数 |

脚本只对白名单表达式求值，编译后按不可变程序复用，脚本没有循环、导入、反射、文件、网络、进程和设备权限。通过图中的动作节点显式写变量或触发场景。每图最多 4 段脚本，每段最多 2048 字节、8 个字段、8 次事件读取、64 个操作和 10 层表达式，字符串拼接上限 1024 字节，单次输出最多 4 KiB。算术使用有理数，运算结果分子分母上限 512 位，格式化数值最长 64 字节。每段有 50 毫秒协作式时限，超限或输入不合规时终止后续动作。整图模拟、单步调试和回放共享一个独立的 1 秒并发槽。

### 复用已保存脚本

在「工作流编排」添加「引用脚本」节点，从下拉菜单选择另一个已保存工作流及其中的内联脚本。「脚本工作室」的来源链接可直接打开该脚本。来源工作流可以保持暂停。调用方只执行所选脚本，使用脚本输出作为下一节点的输入，沿自己的执行路径和权限运行。内联与引用步骤合计每图最多四个。

例如在 `sensor-library` 工作流的 `convert` 步骤填写 `label = text(read("/value")) + " °C"`。保存来源后，在调用方将引用节点接到 `publish`，再在「更新变量」中以 `/label` 映射变量值。工作流 YAML 的等价节点如下。Web 编辑、图 API 和工作流部署文件共用字段和校验。

~~~yaml
- id: format
  script_ref:
    workflow: sensor-library
    node: convert
  next: publish
~~~

单图导入前须在目的实例保存来源。整组 YAML 可同时导入来源与调用方。禁止引用本图或另一引用节点。若需移除仍被引用的来源，先修改调用方的引用。修改来源脚本正文会取消受影响调用方尚在防抖窗口内的事件。修改来源标题仍保留这些事件。已经开始的执行沿用接收时的工作流集合版本，隔离回放使用留存的原集合版本。同一版本的相同源码共享编译结果，无额外常驻执行协程。

### 温度滞回、叠字与插播

在「工作流」选择「温度滞回示例」，或从节点库添加「阈值滞回」。每次输入从固定的 JSON 指针取数字。达到上限进入告警，达到下限解除告警。两限之间保持上次状态。状态变量应使用专用布尔键。变量缺失或过期时从正常开始，每次有效采样刷新 TTL。缺值、字符串读数、非法数字或状态类型冲突会停止该路径。上下限使用精确 JSON 数字，高阈值须严格大于低阈值。

工作流 YAML 的步骤结构如下。通过工作台导入导出此文件，与图 API 共用字段和校验。

```yaml
- id: threshold
  hysteresis:
    namespace: business
    key: temperature.high
    path: /temperature
    high: 30
    low: 27
    ttl_seconds: 60
  next: format
```

下游步骤可读取 `/event/temperature`、`/hot` 和 `/edge`。`edge` 为 `raised`、`cleared` 或 `steady`。可先由脚本产生 `label` 和 `edge`，再用「更新变量」将 `/label` 写入 `business:display.temperature`。在文字图层把数据字段设为 `value`，并绑定该变量。若要高温时播一遍提示视频，将全屏视频的出现规则设为「事件」和「播一次」，令条件 `/edge` 等于字符串 `raised` 后执行固定「控制出现规则」动作。素材结束后恢复底层场景。低温解除若也需要立即撤下插播，可用独立的 `cleared` 分支取消同一规则。

模拟或单步调试默认从正常开始。可在步骤属性选择「模拟初始状态」，或用 API 字段 `initial_hot` 提供以滞回节点 ID 为键的布尔对象。模拟不访问运行中的状态变量。启用隔离回放时，回放使用原事件、图版本、时间及当时各步骤观察到的初始冷热状态。执行日志不回显事件或状态值。

对于 HTTP 集成账号和绑定账号的 MQTT 客户端，状态键须同时在 `read` 和 `write` 授权中。写入叠字的业务键和出现规则分别需要对应的独立授权。实时状态沿用变量容量与可选持久化，每个状态只占一个键，比较和刷新在同一存储锁内完成。节点没有独立后台协程或定时器。状态在后续动作前提交，后续素材或场景动作失败时可从执行记录排查，已提交状态仍会生效。

## 自动触发

每个图可选一种自动触发方式。手动和 HTTP 入口同时保留。自动事件都有 `trigger` 和 Unix 秒 `at`，可点「载入自动触发样本」测试分支。自动触发和手动执行共用正式并发槽、去重和冷却，资源不足会跳过并显示计数。

| 字段 | 行为 |
| --- | --- |
| `interval_seconds` | 5–86400 秒。启用一个完整周期后首次触发，按单调时钟计算周期。错过多个周期时合并为一次，事件中 `trigger` 为 `interval` |
| `schedule` | 复用[日历时段](calendar-schedule.md)的时区、星期、额外生效与排除日期规则。按服务日期最多触发一次，跨午夜归于开始日。秋季回拨产生的第二个窗口跳过已触发的日期。事件含 `trigger=calendar` 和 `date`。时段内首次启用或暂停后重新启用立即触发。重启时可用补偿检查点跳过已触发的日期 |
| `interval_seconds` 与 `schedule` | 「日历内周期」从每个时段开头触发，按周期重复，到结束时间停止。事件含 `trigger=calendar_interval`、`date`、`scheduled_at` 和 `catch_up` |
| `catch_up_seconds` | 三种时间触发可选，0–86400 秒，默认 0。补偿窗口内最多执行最近一次漏跑，当前活动时段的到期机会优先 |
| `alert` | 例如 `{"source":"camera-1","reason":"input_retry","edge":"both"}`。每秒读取网关状态，按出现 `raised`、解除 `cleared` 或两者 `both` 触发。事件含 `trigger=alert`、来源、目标、原因和实际边沿。已存在的告警在首次采样时算出现，短于采样间隔的事件可能错过 |

来源告警包括 `input_retry`、`input_stalled`、`keyframe_wait`、`packet_loss`、`queue_overflow`。目标告警包括 `registration_retry`、`first_frame_wait`、`output_stalled`，须同时填写 `target`。告警与三种时间触发互斥。「运行状态」可按图 ID、触发方式、时区和调度状态筛选。三种时间触发显示下次执行时间，告警显示下次检查时刻。展开可查看规则时区、最近计划、最近结果、跳过及补偿尝试次数。点击「刷新记录」会保留仍在列表中的展开项和筛选条件。

`GET /api/workflow` 的 `schedules[]` 中，`time_zone` 是日历规则的 IANA 时区。`next`、`last_scheduled` 和 `last` 分别是下一次执行或检查、最近一次计划和最近一次结果的 RFC 3339 时间，工作台统一显示 UTC。日历日期用完后省略 `next`，显示「无后续计划」。

### 指定模拟时间与预览触发

在工作流的「调试」或脚本工作室的「隔离调试」填写「模拟时间（UTC）」，或点击「固定为现在」取得可复用的时间。留空使用网关当前时间。运行中的时间触发和事件快照仍按网关时钟独立推进。样本 JSON 中的 `at` 等字段是输入数据，模拟时间是用来判定 `fresh()` 等操作的时钟。已保存版本执行使用当前接收时间，隔离回放使用原事件接收时间。

对固定周期、日历时段和日历内周期，可点击「预览触发时间」，查看从指定起点开始的最多五次触发。固定周期模拟从起点后一个周期开始。日历沿用规则的 IANA 时区、活动时段和日期例外，输出时间统一显示为 UTC。日历时段已在活动窗口内时，按新启用时首次检查的行为生成样本。预览按一次独立、没有停机历史的启用计算。点击某时刻的「载入样本」，会把模拟时钟和 JSON 样本一起填入，可接着运行「模拟执行」检查节点路径。

预览、模拟、单步和隔离回放共用一个模拟并发槽及一秒服务端预算，不占用正式执行并发。预览复用实际调度的下次执行时间和派发判断，最多检查五个计划点，不启动后台调度或拉流。模拟校验动作参数，但不会写变量、录制、导播、投递消息或追加正式执行记录。

### 画质连续低分

在「画质增强 → 采样与健康诊断」设置 1–100 的低分提醒阈值并保存应用。在「工作流编排 → 自动触发 → 网关告警」选择「画质连续低分」、来源和告警滤镜。工作流文件、API 和专家 JSON 使用相同字段，例如：

~~~yaml
alert: {source: camera-1, filter: gate-quality, reason: quality_low, edge: both}
~~~

用 `filter` 标识来源的增强分支，`target` 留空。虚拟通道如 `camera-1#wide` 应填写该通道对应的 `virtual-camera-1-wide`。在「载入自动触发样本」检查 `/edge`、`/score` 和 `/threshold` 分支。实时事件另带 `source`、`filter`、`reason`、`trigger` 和 `at`，只发送数值证据和标识，保护画面与外部变量内容。管理员可用固定的更新变量、事件录像或通知动作响应，外部请求需另获图和目标动作授权。

测光在现有编码分支内运行，工作流不会额外拉流。连续三个样本低于阈值触发 `raised`，恢复至阈值或以上触发 `cleared`，状态持续时不会每秒重复触发。阈值或测光区更改后重新收集三次样本。采样中断超过两倍间隔加一秒、空闲、关闭增强或阈值为零时，保留上次告警边沿并等待可用证据。该行为可通过 `TestWorkflowQualityAlertEdgesAndYAML` 和 `TestEnhancementBrowserAgainstLiveGateway` 复测。详见[画质增强](adaptive-image-enhancement.md)。

在工作流页点「刷新记录」，展开「调试与执行记录 → 运行状态」查看最近一次调度采样。编辑账号可同源读取 `GET /api/workflow` 的 `schedules[].quality`。`clear` 和 `raised` 显示滤镜、分数、阈值与采样时间，`waiting` 表示等待有效样本，`held` 表示证据中断且沿用已出现的告警。后两种状态隐藏旧分数。暂停工作流后移除监测项。选择「出现与解除时」可分别载入两种模拟边沿，按「模拟执行」核对各自的执行路径。模拟与状态查询都不会启动空闲分支或改写现场变量。

### 只在工作时段按周期执行

在「工作流编排 → 自动触发」选择「日历内周期」。以下工作流在上海时区的工作日 09:00 起每半小时写一次本地诊断变量。最后一次在 17:30，18:00 结束。可将此示例放入工作流部署文件，也可在「导入整组」预检后应用，再按需启用。单图 YAML 或 `POST /api/workflow/graphs` 的 `graph` 对象只需使用 `graphs` 下的图定义。

~~~yaml
schema: streambridge-workflows/v1
graphs:
  - id: business-hours-check
    name: 工作时段检查
    paused: true
    entry: mark
    interval_seconds: 1800
    schedule:
      time_zone: Asia/Shanghai
      start: '09:00'
      end: '18:00'
      days: [mon, tue, wed, thu, fri]
    nodes:
      - id: mark
        action: set_variable
        value_path: /scheduled_at
        payload: {namespace: business, key: schedule.last, type: number, ttl_seconds: 2400}
~~~

每个实际窗口含起点、排除结束点。时段内首次启用从下一个计划开始。若进程晚醒且当前窗口仍开放，合并为该窗口内最近一次已到期的计划。跨午夜归于窗口开始的本地日期。夏令时跳过的本地时间没有可执行计划。连续窗口按实际经过的秒数排程，秋季回拨若产生两个不相连的合法窗口，每个窗口各有自己的起点。事件的 `date` 为服务日期，`scheduled_at` 和 `at` 分别为计划和实际派发的 Unix 秒。

### 停机补偿

在三种时间触发中可设置「停机补偿窗口（秒）」。例如每 5 分钟刷新一次，重启时补跑最近 15 分钟内一次漏跑的计划。将以下字段加入该工作流定义。

~~~yaml
interval_seconds: 300
catch_up_seconds: 900
~~~

开启后，单独固定周期和日历时段的定时事件也会提供 Unix 秒 `scheduled_at` 和布尔值 `catch_up`，`at` 仍是实际派发时间。单独日历以时段起点计算补偿期限，从已结束时段选择补偿，正常活动时段优先且同一已派发的服务日期不会重复。单独固定周期跨重启保留周期相位，多个缺口合并为最近一个计划。

日历内周期在活动时段有到期计划时以该时段最新的计划为准。若计划时间早于重启且仍在补偿窗口内，标记为补偿。时段外重启也可能补跑最近一次漏掉的计划。要求业务只在配置时段执行时保持 `catch_up_seconds: 0`。首次启用、暂停后再启用、不可读的检查点以及不匹配的定义版本都从当前计划开始。修改周期、窗口或补偿期限会重新计算下次时间。修改名称等元数据会保留未变的后续计划，规则发布前尚未派发的旧版本补偿会取消。

检查点位于配置同目录的 `.streambridge-schedule-<配置文件名>.json`，最多 8 KiB、八个工作流，只保存游标、服务日期和定义版本。工作台在启用设置或有定时事件派发时批量原子更新。选用补偿的定时事件须先写好检查点才派发。写入失败可在「运行状态」或 `GET /api/workflow` 的 `schedules[].checkpoint` 查看，失败事件跳过。正式并发槽拒绝、冷却或动作失败都不会重试。进程若在写入检查点后、派发前退出，该次机会已消费。检查点适用于单一运行实例，使用相同目录和主配置启动。保持目录可写并仅授予服务和部署管理员访问。

三种时间触发共用一个调度协程和一个定时器，按最近的计划点唤醒。只调整星期、生效或排除日期的顺序会保留现有计划。有限日期用完且没有其他计划、告警或防抖任务时，协程退出并释放定时器。补偿计数和执行详情属于当前进程，检查点内没有业务载荷。

只有启用 `catch_up_seconds > 0` 的工作流才写入检查点。暂停、删除或关闭最后一项补偿时，网关核对私有文件身份和内容摘要，仅清理与本实例最近一次成功写入内容一致的检查点。不同版本、内容已被替换或损坏的文件和符号链接保留供运维核查。写入失败时「运行状态」显示「检查点不可写」，请检查配置目录权限及剩余空间。

## 条件与动作

条件路径使用 JSON Pointer。例：/sensors/0/temperature 是 sensors 数组首项中的 temperature，空路径指整个事件。属性名含 / 或 ~ 时分别写成 ~1 和 ~0。路径最多 128 字节、8 层。

| 比较 | 匹配规则 |
| --- | --- |
| 存在、缺失 | 值为 null 的已定义属性仍算存在 |
| 等于、不等于 | 支持字符串、布尔、null 和有界 JSON 数值。缺失、数组、对象和不同类型不会匹配 |
| 大于、大于等于、小于、小于等于 | 仅比较数字，后端按有理数精确比较 |

部分动作可取整个事件作为参数，也可设置固定 JSON 对象。更新变量支持指定 JSON Pointer，把事件中的值映射到固定动作参数的 `value`。使用映射时，固定参数应包含变量名、类型和有效期，省略 `value`。工作流内部身份可写入内置与已启用的自定义命名空间，所有命名空间共用变量存储及容量。

| 动作 | 参数和效果 |
| --- | --- |
| set_variable | 使用 `namespace`、`key`、`type`、`value`、`ttl_seconds`。省略 `namespace` 时写入 `web`。绑定到动态图层的变量写入后会同步更新素材 |
| recording_trigger | 使用 source 触发已配置的事件录像 |
| director_scene | 使用场景导演命令。可读取、触发、取消或续期。来源、模板和场景必须对运行实例有效 |
| appearance | 通过固定 `source`、`filter`、`rule` 和 `action` 控制出现规则。`trigger` 接受手动规则和事件规则，事件规则还要求准确的 `event`。`cancel` 可取消非常驻规则，省略 `event` |
| webhook | 将通知交给固定 `receiver`。明确填写 `level`，允许 `info`、`warning`、`critical`。成功的步骤返回排队回执 |
| snapshot | 从固定 `source` 读取下一可解码视频关键帧，生成可限时下载的 JPEG |
| mqtt_publish | 选择固定 `client`、主题别名 `destination` 和 `level`，返回排队回执 |
| gb_playback | 对一个固定 GB 注册目标暂停点播、允许新点播或恢复配置默认 |

模拟会编译完整的图并校验样本所走路径的动作参数。运行时设备是否可用、录像容量和变量写入配额由实际执行检查。运行从入口顺序执行；遇到失败停止，前面已成功的动作仍然生效。图禁止循环和不可达节点，多个条件分支可连接到同一后续步骤。

固定参数示例为 `{"namespace":"business","key":"display.temperature","type":"string","ttl_seconds":60}`，另设 `value_path` 为 `/label`。运行后可在工作台「变量中心」选择 `business` 查看该值，或者通过认证 `GET /api/variables?namespace=business&key=display.temperature` 读取。JSON 文字素材失败时，工作流记录动作失败，变量仍可读取。

在「控制出现规则」节点选择视频源、滤镜模板和规则。表单按来源筛选已绑定模板，按动作筛选规则，并从配置读取固定事件名。外部事件可以决定图走哪条分支，动作目的地只由保存的图决定。专家 JSON 和 YAML 中使用同一组固定参数。虚拟通道继承模板里的规则，运行时使用独立的 `virtual-来源-通道` 标识。以下示例触发虚拟通道 `wide` 上的 `insert`，规则定义、播放时限和恢复行为见[场景导演](scene-director.md#出现规则与插播验收)。

~~~json
{"source":"cam#wide","filter":"virtual-cam-wide","rule":"insert","action":"trigger","event":"alarm"}
~~~

### 工作流 Webhook

在「网络与日志 → Webhook 告警」为接收方设置实例内唯一的 ID，打开「接收工作流通知」，保存并重启。动作选择「发送 Webhook 通知」，填写接收方和级别。网关以 Standard `run --web` 启动后可实际投递。工作流 YAML 与 API 使用同一固定参数。

~~~yaml
- id: notify
  action: webhook
  payload: {receiver: operations, level: warning}
~~~

工作流投递的 JSON 类型为 `streambridge.workflow`，包含 UTC 时间及 `workflow` 对象中的接收方、级别、图 ID、图版本、节点、触发方式和回执。事件体、外部事件 ID、变量值、目标地址、密钥不随通知发送。原有健康告警使用 `streambridge.alert`。HTTP integration 账号和绑定账号的 MQTT 客户端需同时在 `workflows` 和 `webhooks` 中列出准确授权的图与接收方。整图各分支在执行前校验权限。独立编辑模式可模拟、单步、导入导出。隔离回放和模拟都不产生通知。

「日历内周期」通过 Webhook 和 MQTT 出站时，通知的 `workflow.origin` 为 `calendar_interval`。每次实际入队产生一个新回执。已入队的 Webhook 通知重试或从磁盘补发时沿用原回执。若 Webhook 转发至 RabbitMQ，AMQP `message_id` 使用同一回执。详见[适配器部署与复现](../tools/telemetry/README.md#工作流通知发布到-rabbitmq)。

工作流轨迹的 `queued` 表示通知已进入现有有界队列。运行状态 Webhook 投递记录以同一 `receipt` 关联 HTTP 成败，请求头 `X-StreamBridge-Event-ID` 亦使用该回执，重试和可选磁盘补发保持不变。HTTP 2xx 记为送达。队列满时动作失败，可按动作重试配置在入队前重试。暂停图只取消待防抖事件，已入队通知随后处理。接收方暂停期间不处理补发；重新启用同一 ID 后仍在有效期内的通知可补发。如果已关闭工作流投递或换掉 ID，启用的发送器会清除对应积压。重启前若必须保留已入队通知，先等队列处理完成。详见[Webhook 运维配置](operations.md#webhook-告警)。

### 工作流截图

在节点库选择「捕获视频截图」，在属性中选择原画、滤镜输出或虚拟通道。需要隐私遮罩时，选择包含遮罩的输出。网关会在三秒整图执行时限内等待当前输出的下一帧可解码随机访问帧。输入或处理分支变更时，本次截图失败，可重新触发。滤镜输出无法生成画面时不会转用原画。

~~~yaml
- id: capture
  action: snapshot
  payload: {source: cam/mask}
~~~

HTTP integration 账号和绑定账号的 MQTT 客户端须同时获准触发该图，并在 `snapshots` 中列出完整画面标识。`cam`、`cam/mask` 和 `cam#wide` 分别授权。执行历史的「下载截图」供工作台编辑者使用，对应同源认证接口为 `GET /api/workflow/snapshot?receipt=…`。集成入口只返回事件受理结果。模拟、单步和隔离回放不会打开媒体分支或生成图片。

需要 Standard `run --web` 和可用的 FFmpeg。一次只处理一张截图，和兼容预览、历史导出共用解码预算。单张不超过 8 MiB，进程最多保留 8 张、合计 16 MiB，分别在两分钟内到期。先达到容量上限时淘汰最早图片。图片不落盘。下载同一时间只处理一个请求，单次写响应最多五秒。

### 工作流 MQTT 出站

在「网络与日志 → 消息与告警」为一个 MQTT 客户端添加「工作流出站主题」，例如别名 `ops` 对应 `outgoing/ops`。发布客户端 ID 在网关的 MQTT 配置中须唯一。每个客户端最多八个主题，实际主题不可包含通配符，也不能落在任何已配置 MQTT 输入前缀下。专用发送客户端可开启「此客户端仅发布通知」。修改客户端、别名和主题后保存并重启 Standard `run --web`。在工作流节点库选择「发送 MQTT 通知」，用属性面板选择客户端、主题别名和级别。

~~~yaml
- id: notify
  action: mqtt_publish
  payload: {client: edge, destination: ops, level: warning}
~~~

工作流 YAML、API 和专家 JSON 均采用这三个固定字段。`level` 可取 `info`、`warning` 或 `critical`。发送 `streambridge.workflow` JSON，包含 UTC 时间，以及 `workflow` 中的客户端 ID、主题别名、级别、图 ID、修订、节点、触发方式和随机回执。外部事件 ID、事件载荷、业务变量和 Broker 地址都不会传给接收端。单步、模拟和隔离回放只校验配置。

HTTP integration 账号须在 `workflows` 授权图 ID，并在 `mqtt_publish` 列出准确的 `客户端 ID/主题别名`，例如 `edge/ops`。若由 MQTT 消息触发，接收客户端还须启用 `publish_triggers`，并通过 `workflow_account` 绑定同样具有两项权限的 integration 账号。准入会检查当前已保存图的全部分支。Broker ACL 可将发布权限限制在具体出站主题。

执行轨迹显示 `queued` 后，工作台「执行记录」可刷新出站结果，也可用编辑权限读取 `GET /api/workflow` 的 `mqtt_deliveries` 按回执关联。`written` 表示本机写出，QoS 0 无 PUBACK。连接不确定时显示写出结果未知。消息不保留，发生断线、过期或关停时丢弃未发项，重连不重放。

双向客户端复用已有 MQTT 连接，出站增加一个 worker。仅发布客户端不建立入站订阅、不分配入站队列，只运行出站 worker。每客户端最多八条排队通知和一次在途发送。排队超过三秒丢弃。出站客户端的 Paho 写入等待上限为一秒，等待本机写出回执最多再一秒。队列满时该节点可以按图的重试设置重新尝试入队，成功入队后发送一次。最近 32 条结果保存在内存，重启时清空。

### 工作流控制 GB 点播

在 Standard 网关的工作流节点库选择「控制 GB 点播」。在属性面板选择视频源、GB 目标和动作。独立注册的虚拟通道使用 `cam#wide` 形式的来源 ID。若多个通道共用同一个 GB 注册，暂停动作覆盖该注册下的全部通道。工作流 YAML、API 和专家 JSON 使用同一组固定字段。

来源 ID、虚拟通道 ID、目标 ID 和设备 ID 分别限 1–128 个 ASCII 字符，允许大小写字母、数字、点、下划线和短横线。来源 ID 与虚拟通道 ID 禁用单点和双点。复合来源 `来源#虚拟通道` 的两段独立校验。表单提示不符合要求的标识，并提供可用值供替换。

~~~yaml
- id: playback
  action: gb_playback
  payload: {source: cam, id: primary, device_id: device-one, action: pause}
~~~

| 动作 | 运行效果 |
| --- | --- |
| `pause` | 回收该注册正在发送和等待 ACK 的点播会话，拒绝新 INVITE，保留 SIP 注册、心跳和目录 |
| `resume` | 允许平台再次发起 INVITE，待平台点播后恢复媒体 |
| `reset` | 清除临时设置，恢复目标配置的 `playback_paused` 默认值 |

临时设置可在「运行状态」核对，保存工作流不会改变它。网关重启后读取 YAML 默认值。模拟、单步调试和隔离回放只校验参数。目标重名、不可用或点播状态在读取后被其他操作者修改时，执行历史会记录失败原因。状态冲突由操作者重新确认。

HTTP integration 账号必须在 `workflows` 中获准运行该图，并在 `gb_playback` 中逐条列出 `来源/目标 ID/设备 ID/动作`，例如 `cam/primary/device-one/pause`。若由 MQTT 事件触发，还需要在接收客户端启用 `gb_playback_triggers`，并以 `workflow_account` 绑定拥有同样授权的 integration 账号。全部图分支均须通过授权。事件字段无法改写目标和动作。

## MQTT 工作流与服务账号

在 Standard 的「网络与日志」页配置主客户端或附加客户端。配置工作流主题时使用 run --web。每个客户端可单独设置以下字段和「暂停 MQTT 客户端」开关，保存后重启网关生效。暂停会保留主题、授权和凭据引用，不建立对应连接或分配消息队列。工作流可在工作流页独立暂停和恢复。

| 字段 | 示例 | 作用 |
| --- | --- | --- |
| disabled | true | 暂停此客户端。省略或设为 false 表示按已有配置启用 |
| workflow_ids | [sensor] | 允许触发的图 ID，最多 8 个，默认关闭 |
| workflow_rate | 2 | 每客户端所有图合计每秒 1 至 32 条，0 使用默认值 2 |
| workflow_account | sensor-relay | 可选，绑定 --web-accounts-file 中的 integration 账号 ID |
| workflow_publish | [{id: ops, topic: outgoing/ops}] | 可选，预先绑定发布主题，供出站节点按别名选择 |
| publish_triggers | true | 允许此输入客户端触发出站节点，另需绑定账号和精确发布授权 |
| gb_playback_triggers | true | 允许此输入客户端触发 GB 点播节点，另需绑定账号和精确点播授权 |
| publish_only | true | 此客户端只发通知，需要配置出站主题，停用所有入站订阅 |

例如在前缀 edge 下，向 edge/workflow/sensor/trigger 发布一条 JSON 消息。载荷最多 16 KiB，顶层只接受 event_id 和 payload。使用新事件 ID，避免在十分钟去重窗口内与 HTTP 调用重复。请关闭保留消息，网关忽略 retained 和 DUP。

~~~json
{"event_id":"sensor-42","payload":{"value":23.5}}
~~~

工作流中设置固定动作 set_variable，参数为 {"namespace":"business","key":"temperature","type":"number","ttl_seconds":60}，将 value_path 设为 /value。账号需要在 workflows 中列出 sensor，在 write 中列出 business:temperature。在变量中心选择 business 查看数值和到期状态。

绑定服务账号时，客户端只订阅列出的工作流主题，不再接收直接叠字、场景和录像主题。每次事件按当前工作流版本复核所有分支的授权。账号缺失、角色不符或任一动作越权时，整次触发被拒绝。录像和场景还需分别启用 `recording_triggers` 和 `scene_triggers`。出现规则要求绑定账号、启用 `scene_triggers` 并授予对应的 `appearances`，Webhook 要求绑定账号并授予对应的 `webhooks`。账号 ID 由网关配置决定，消息无需携带登录码。未绑定的旧客户端仍按工作流列表、固定动作参数和原有开关处理已有动作。

HTTP 与 MQTT 共用去重、并发、防抖和执行历史。每个客户端复用原有 16 条输入消息队列和单消费者，权限复核沿用已编译的动作目标。启用 `persist_delivery_receipts` 的图要求 MQTT 客户端绑定 `workflow_account`，缺少账号时拒绝入站。MQTT 入口沿用现有订阅和投递语义，工作流内部去重不增加 MQTT 回执主题。

## 工作台查看外置适配器

Standard 的工作流页可以同时查看本机的消息桥接、通知发布、工业采集和模型推理进程。先按[适配器部署说明](../tools/telemetry/README.md#本机查看适配器运行状态)给各进程设置 `--status-id`。网关服务使用同一私有状态目录，并显式列出可展示的公开别名。下面的例子使用两个别名。

~~~sh
export STREAMBRIDGE_TELEMETRY_STATUS=/var/lib/streambridge/adapter-status
export STREAMBRIDGE_TELEMETRY_ALIASES=temperature-input,temperature-output
~~~

在网关服务环境配置并重启 Standard `run --web`。别名用英文逗号分隔，最多 32 个，首位为小写英文字母，其余为小写字母、数字、短横线或下划线，每项最多 48 个字符且必须唯一。路径须为本机绝对路径，使用素材目录外的独立私有目录。各级路径使用实际目录名。权限要求见[本机状态目录](../tools/telemetry/README.md#本机查看适配器运行状态)。网关读取此目录只需要读和进入目录权限。别名和目录由启动环境限定，常规配置保存、导入及工作流发布均沿用该范围。清空别名并重启可停用监测。独立 `edit`、Lite 和 Lite-Web 保持关闭。

使用编辑账号打开「工作流 → 外置适配器」。支持按别名、协议、状态筛选。展开某行可核对当前步骤、在途与峰值、网关受理、确认、异常断开、重连和最近成功、失败与重试的 UTC 时间。数据来自本机快照。入站「已发确认」表示确认已提交给传输层，出站「对端确认」表示对端已受理。最终业务执行结果请查「执行记录」。折叠面板、切换到其他页面、隐藏浏览器标签或锁定工作台会停止刷新。启停进程和修改接入参数仍由部署端管理。

| 条件 | 工作台与 API 行为 |
| --- | --- |
| 已启用 | 编辑账号的 `GET /api/workflow` 增加 `adapter_monitor: true`。展开面板才请求 `GET /api/workflow/adapters`，之后每 15 秒刷新，支持手动刷新。返回 `sampled_at_ms` 和按部署顺序排列的 `adapters[]`。每项含 `alias`、`health` 及有效快照。为保留 63 位计数精度，`counts` 内各值使用十进制字符串 |
| 授权 | 复用工作流的 Bearer 编辑码和同源检查。未登录返回 401，整机只读、`viewer`、`observer`、`integration` 及跨站访问返回 403。接口仅支持无查询参数、无请求体的 GET |
| 过期或损坏 | 活动快照超过 45 秒或超前超过 5 秒显示 `stale`。文件缺失、链接、权限异常、超过 2 KiB、字段重复或格式错误显示 `unavailable`。这两种情况仅返回别名和健康状态。正常停止和错误退出保留最后的统计。单个异常文件独立处理 |
| 读取失败 | 未启用返回 404。别名列表或根目录不合规返回 503。每实例同时最多一次读取，两次读取起点至少相隔一秒，超限返回 429 和 `Retry-After: 1`。读取错误提示使用固定原因 |

网关按别名依次读取固定文件，跳过未列出的文件。读取结束即关闭目录和文件，单次使用一个 2 KiB 输入缓冲区。模块不创建常驻协程、文件监视器、连接、子进程或历史缓存。监测和媒体处理分别运行。

## HTTP 事件入口

向 /api/workflow/input 发送 POST，Content-Type 为 application/json，并提供编辑或 integration 账号的 Bearer 认证。node_id 写成 graph. 加工作流 ID。event_id 也可通过 X-Idempotency-Key 提供。为每个适配器分配独立 integration 账号，授权固定工作流和每个可能执行的动作目标。服务账号响应仅含 accepted 和 pending。[RabbitMQ 工作流输入和变量发布](../tools/telemetry/README.md#rabbitmq-工作流输入和变量发布)

示例请求体：

    {"event_id":"sensor-report-042","node_id":"graph.temperature","payload":{"sensors":[{"temperature":27.3}]}}

事件 ID 使用 1–128 字节 ASCII 字母、数字、点、短横线或下划线，避开单独的点或两个点。每个事件在整个实例中使用稳定且不含敏感数据的 ID。重复事件或已执行失败的事件保留在去重窗口中，以免部分成功的动作被再次执行。

HTTP 200 表示执行成功。202 表示进入防抖等待，执行结果见历史。409 的 `X-Workflow-Reason` 响应头用 `duplicate`、`cooldown`、`paused` 或 `revision` 区分重复、冷却、暂停和版本变化。429 表示并发或去重容量已满。422 表示节点或动作失败。

同一个 HTTP 输入重投时沿用账号、事件 ID、节点和完全相同的 `payload` JSON 字节。请求顶层字段和 `X-Idempotency-Key` 各只接受一次。重投仍需通过当前授权。重复响应沿用 HTTP 409 和 `X-Workflow-Reason: duplicate`，并通过 `X-Workflow-Delivery` 回传状态。状态用于确认网关已接收的同一事件，不含载荷、凭据或其他账号的执行结果。

| `X-Workflow-Delivery` | 含义与调用方处理 |
| --- | --- |
| `succeeded` | 原执行成功。已入队的出站通知仍需查询自己的投递回执 |
| `pending` | 仍在防抖等待。可以确认受理，后续查执行结果 |
| `processing` | 正在执行。用原事件 ID 有界重试 |
| `failed` | 原执行失败。检查执行历史及前面已成功的动作 |
| `canceled` / `superseded` | 已取消或被新事件取代，按业务策略处理 |
| `conflict` | 同一 ID 对应不同账号、节点、载荷或其他输入入口，拒绝确认 |
| `uncertain` | 受理后中断或最终回执写入失败，网关保留去重标记。停止自动重试，核对执行历史和目标系统实际状态 |

默认在内存去重，最多 4096 项，入站起十分钟有效，重启清空。每个 HTTP 事件只增加摘要和状态，不新增工作线程、定时器或磁盘写入。缺少已知回执时保留「未确认」状态，到达重试上限后转人工或死信。十分钟后同一 ID 可作为新事件执行。对可能晚到的消息，在发送方设置期限并保留原采样时间。[适配器确认行为](../tools/telemetry/README.md#rabbitmq-工作流输入和变量发布)

### 跨重启入站去重

Standard `run --web` 打开「工作流 → 记录与回放 → 跨重启保留入站去重回执」，保存所选图后对新事件生效。主配置 `workflow_set.graphs[]`、独立工作流 YAML 和 `POST /api/workflow/graphs` 的 `graph` 共用以下字段。它独立于执行归档和回放保留时间。

~~~yaml
persist_delivery_receipts: true
~~~

适用范围为授权的 `POST /api/workflow/input` 图事件及绑定集成账号的 MQTT 图事件。独立 `edit` 可配置此选项，收到要求持久回执的图事件时拒绝执行。手动命令、内置动作、调度及告警继续使用内存去重。每次重投先复核当前权限和暂停状态。相同集成账号 ID 可以轮换登录码，工作台编辑者共用编辑身份。相同 ID 的事件必须匹配身份、HTTP 或 MQTT 入口、图 ID 和原始载荷字节。调整图版本也会保留原回执，防止旧消息触发新动作。

受理前先原子写入未确认标记，执行后再提交状态。防抖期间仅在内存保留待执行内容。正常停机、暂停或替换图时取消等待动作，较新事件可取代先前动作。进程异常退出时，重启后只恢复原有去重标记和已确认的状态，不会自动补发。未确认事件可能已经产生部分或全部副作用，外部目标仍需按自身回执或业务键核对。网关内的执行成功也可能仅表示出站通知已进入队列。

所有图合计最多 256 条持久回执，计入全局 4096 项，沿用最初十分钟的到期时间。满额时新持久事件返回 HTTP 429，已受理的事件仍可查询。关闭选项或删除图后停止新增持久回执，原回执保留到期。读取失败、校验不通过、实例锁冲突时暂停图的 HTTP 和 MQTT 入站，修复后重启或重新保存图以重试加载。动作前写盘失败会阻止本次动作。最终写盘失败时保留未确认标记。HTTP 503 配 `X-Workflow-Reason: receipt_unavailable` 表示无法确认受理或结果，调用方只能沿用原 ID 和原始请求进行有界重试。

在「工作流 → 调试与执行记录 → 运行状态」刷新记录，或从编辑者同源 `GET /api/workflow` 读取 `delivery_receipts`。`state` 的值为 `memory`、`ready`、`draining`、`unavailable` 或 `write_failed`，分别对应内存、已启用、等待旧回执到期、加载不可用和写入失败。`retained`、`uncertain` 和 `limit` 为已保留数、待人工核对数和实例上限。状态只提供计数，查询具体投递用原请求重投。

私有文件为主配置同目录的 `.streambridge-workflow-delivery-<配置文件名>.bin`，最大 18,724 字节。每项只含事件 ID 摘要、身份与输入摘要、原绝对到期时间和状态码。文件末尾有完整性校验，保持目录可写且位于素材目录之外。使用独占锁文件和暂存文件，Linux、macOS 文件权限为 `0600`，Windows 通过目录 ACL 限制服务账号及部署管理员。请同步系统时钟并在同一配置路径启动单个实例。恢复旧备份或移动配置前先核对窗口内未完成的业务。

启用后持有一个目录和一个锁文件句柄，有效回执共用一个到期定时器，相邻到期可合并约一秒清理。清理失败后约 30 秒重试一次，后续写入或重新加载会再次尝试。停用且清理完毕后释放句柄。同步写只占用工作流调度路径，不持有媒体锁。优先为重复执行代价高、频率低的图启用。高频遥测应按实际磁盘延迟和每十分钟容量选择策略。

### 防抖与编排命令

每图可配 `debounce_ms`，默认 0，最大 60000 毫秒。手动、HTTP 和 MQTT 输入共享一个待处理槽，保留最后一个事件并重置计时。先前的 ID 仍计入去重。暂停、删除和替换图会取消该图的待处理事件，恢复版本和关闭工作台会取消全部待处理事件。自动触发直接竞争执行槽。每个动作可配 `retries` 为 0–2 次，默认 0。仅在写入前容量或快照失败、录像或 Webhook 队列已满、场景冷却或容量不足时重试失败动作，退避 100 和 200 毫秒，共用整图 3 秒的上下文时限。

编排 API 使用 `/api/workflow/graphs`。GET 返回 `current`、`versions` 和 `automatic`。POST 需同源 JSON。定义修改使用 `save`、`delete`、`restore`、`pause` 或 `resume`，并携带最近读取的 `revision`。恢复另需 `restore_revision`。`trigger` 携带 `id`、`event_id`、`payload`，可带 `revision` 锁定当前定义。修改或执行遇到过期修订时返回 409，且 `X-Workflow-Reason: revision`，客户端应核对当前定义后再提交。

整组恢复前可用 `restore_preview`，提供同样的 `revision` 与 `restore_revision` 数字字段。预检校验历史图、脚本和提交容量，仅返回十进制字符串版本号和图 ID 分组 `added`、`updated`、`removed`、`unchanged`、`activated`、`paused`、`script_changed`。`activated` 列出目标版本会启用但当前缺失或暂停的图，`paused` 列出目标版本的全部暂停图，`script_changed` 列出自身定义未改动而引用脚本正文将改变的图。预检不落盘或执行动作，与隔离模拟共用一个并发槽。过期修订返回 409，历史版本不存在返回 404。核对结果后可用同一版本对提交 `restore`。

`simulate` 携带 `graph` 和 `payload`，`debug` 携带 `step` 和自备样本 `payload`。脚本调试会显示自备样本产生的输出。`schedule_preview` 的 `graph` 只需提供 `interval_seconds`、`schedule` 及可选的 `catch_up_seconds`，响应含 `kind`、`samples`（每项含 `at`、`payload`）及可用时段 `window`（`start`、`end`、`active`）。三种命令可携带 RFC 3339 的 `sample_at`，转换成 UTC 后范围为 1970–2199 年。响应回传实际采用的 `sample_at` 和 `side_effects: false`。正式执行、定义修改及 `replay` 不接受自定义时间。

模拟请求可附加 `inspect: true`。响应在原有 `trace` 外增加 `steps`，依执行顺序提供 `id`、选中的 `next` 和原始 JSON `value`。未继续执行时省略 `next`。条件没有读到对应字段时省略 `value`，显式 JSON `null` 则按原值返回。保留值合计最多 16 KiB，超出剩余限额的步骤标记 `omitted: true`。该检查与普通模拟共享一个并发槽和一秒时限。只校验样本和动作参数，不写变量、不执行媒体或外部动作，也不创建正式执行历史。隔离回放仅返回原有轨迹和校验状态。

### 整组 YAML 接口

以下操作使用编辑者 Bearer 认证。POST 的 `Origin` 应为访问工作台的同源 URL，媒体类型使用 `application/yaml`。上传体为原始 YAML 文件。直接发送 JSON 字符串仍可使用单图编辑命令。

| 请求 | 输入 | 响应 |
| --- | --- | --- |
| `GET /api/workflow/graphs?set=export` | 无请求体 | YAML 附件 `streambridge-workflows.yaml` |
| `POST /api/workflow/graphs?set=preview` | 原始 YAML，`X-Workflow-Revision` 取当前 revision 的十进制文本 | `revision`、原始文件摘要 `file`、`total` 及 `added`、`updated`、`removed`、`unchanged` |
| `POST /api/workflow/graphs?set=apply` | 同一份原始 YAML，`X-Workflow-Revision` 与 `X-Workflow-File` 取预检结果 | 新版本 `revision` 的十进制文本 |

预检不落盘。版本或文件字节变化返回 409，重新读取后用新文件预检。签入时检查引用、触发条件、脚本及连线语法。413 表示文件或保留上一版本所需空间超出限额，422 表示文档或工作流结构无效。建议在正式启用各图前用目标实例中的变量、场景和模拟输入逐个试运行。

### 通过网关 YAML 部署整组工作流

Standard 的 `streambridge run --web` 支持在网关主 YAML 中直接声明 `workflow_set`。它与独立的 `workflow_set_file` 二选一。下面的工作流在收到 `graph.temperature` 外部事件后，将 `/reading` 写入业务变量。

```yaml
workflow_set:
  schema: streambridge-workflows/v1
  graphs:
    - id: temperature
      name: 温度读数
      paused: false
      entry: update
      nodes:
        - id: update
          action: set_variable
          value_path: /reading
          payload:
            namespace: business
            key: temperature
            type: number
            ttl_seconds: 60
```

独立部署方式在网关主配置写入 `workflow_set_file: production.yaml`。例如主配置为 `/etc/streambridge/gateway.yaml`，集合文件放在 `/etc/streambridge/gateway.yaml.workflows/production.yaml`。仅填写普通 `.yaml` 或 `.yml` 文件名。Linux 和 macOS 上给目录设 `0700`，文件设 `0600`。Windows 使用仅服务和部署管理员可访问的目录 ACL。目录与文件独立于素材库，拒绝符号链接、硬链接和网络地址。

两种部署共用 `streambridge-workflows/v1` schema、`graphs` 数组、编译和容量限制。安装包的 `configs/workflows.example.yaml` 可直接用作独立文件，也可缩进后放入 `workflow_set`。从工作流页「下载整组」同样能取得示例结构。部署声明省略 `paused` 时图默认暂停，明确设为 `false` 才启用。部署 YAML 不写凭据、访问令牌或带签名的 URL，图内的字符串不展开环境变量。用 `streambridge validate --config gateway.yaml` 检查图、脚本、触发条件和可发布容量。校验和独立 `edit` 不执行发布。无效的启动声明会阻止 `run --web` 启动，先修订声明再启动。

将主 YAML 中的 `workflow_set` 新增、修改或移除后，重新读取磁盘配置再点击「应用配置」，或用当前磁盘修订提交 `POST /api/reload`。`run --web --watch` 会在下一次主配置轮询中自动应用，通常在两秒内。应用前校验整个集合，失败保留旧图、调度和历史。主 YAML 可解析但图定义被拒绝时，工作流页显示拒绝状态。YAML 语法本身无效时查看配置读取错误和网关日志。主配置已加载但工作流版本写入失败时，修复配置目录权限后重新应用。无需重启即可移除内联声明，移除后保留当时的工作流版本。要清空工作流，发布 `graphs: []`。

在工作台「网络与日志 → 工作流部署」查看来源。普通 Web 配置保存保留内联声明和配置中的环境变量占位符。独立文件名可在此处修改。新增、切换或移除独立文件名需要重启，因此从文件切换为内联或反向切换也需要重启。`run --web --watch` 会校验并发布原子替换的同名文件，通常在两秒内。将文件或主 YAML 原子替换为上次发布的有效定义可清除拒绝状态并保留工作流的最新编辑版本。

「配置历史」校验归档内联声明或历史文件名所指向的当前部署文件。无效时显示原因并禁用「恢复此版本」和「回滚并应用」。两个 API 在写入前重新校验，失败返回 422，磁盘配置与工作流保留。回滚并应用会发布变化后的内联集合。仅恢复磁盘时可稍后应用，启用监视时的应用时机取决于下一次轮询。已发布图可在「工作流 → 版本历史与恢复」单独恢复。

YAML、Web 和 API 使用同一工作流版本与历史。成功的整组发布保留可恢复的上一版本，清除旧版本中尚在防抖的触发，已开始的执行使用其接收时的定义。内联声明比较规范化内容。主 YAML 其他字段、注释、映射键顺序和空白变化会保留后续 Web、API 修改或回滚。独立文件按文件名和内容字节比对。声明发生变化时会用新集合覆盖当前图，工作流页及 `GET /api/workflow/graphs` 会同时给出当前版本与 YAML 最近发布版本。脱敏配置导出不含内联图。方案包保留目标实例的部署声明，工作流与专用导出按各自的暂停导入规则迁移。

工作流页可按需点击「核对当前版本」。有草稿时，确认原工作流定义未变，或新工作流 ID 仍可用，才更新编辑基线。草稿、事件样本和当前编辑视图继续可用。若原定义已变更或删除，或新 ID 已被使用，保留草稿和原修订。可以先「导出 YAML」，再确认「载入当前版本」。后续保存仍由服务端检查修订。页面无需轮询。

内联声明复用主配置监视。独立文件监视每两秒从受控目录读取至多 2 MiB 并计算摘要，只编译变化的集合。落盘的当前与历史合计限制为 1 MiB，无新增执行并发额度、媒体进程或外部连接。

配置历史每次请求至多校验八个不同的部署文件，同名声明共享校验结果。`TestWorkflowDeploymentConfigHistoryValidatesBeforeRestore` 覆盖文件缺失、格式无效与修复后的字节级恢复。`scripts/workflow-smoke.cjs` 通过本机 Standard 网关与 Chrome 1366/390 px 验证历史页面、原工作流继续执行、修复后的恢复和换文件重启。

`TestWorkflowInlinePreservesGatewayReferencesAndGraphRevision` 覆盖环境变量引用、主配置保存、精确大整数与语义相同的声明保留工作流修订。`TestWorkflowInlineRejectsInvalidDefinition`、`TestWorkflowInlineConversionRequiresRestartForFileSource` 和 `TestWorkflowDeploymentCLI` 核对无效定义、来源互斥、版本限制和重启要求。`scripts/workflow-smoke.cjs` 使用本机 Standard 可执行文件与 Chrome 1366×900、390×844 核对监听和手动应用，确认拒绝后原图仍实际写入变量，修订后由新图继续执行。另覆盖 Web 保存、草稿冲突、重启及移除内联声明后的版本保留。

## 隔离回放

回放默认关闭。每图可设置 `replay_ttl_seconds` 为 1–600 秒，暂存执行时的事件样本。刷新记录后点击「隔离回放」，或提交 `{"operation":"replay","id":"temperature","event_id":"sensor-report-042","revision":2}`。回放使用原版本和原事件接收时间，返回经过的步骤、校验结果和到期时间。回放只做载荷校验，变量、录像、导演、执行历史和去重状态均无写入，也不返回原始事件和脚本计算值。真实设备可用性及并发配额只在正式执行时检查。

整个实例最多保留 32 份、合计 256 KiB 内存样本。最老样本优先淘汰，单个定时器负责到期清理。关闭回放、删除图、相应版本被淘汰或进程退出时清空相应内存样本。降低时限对既有样本立即生效，延长时限只作用于新样本。已清除样本返回 404。内存样本可包含原始业务信息，输入中请避免凭据或令牌。

### 跨重启的执行记录与定时样本

Standard 使用 `run --web` 时，在「工作流 → 记录与回放」为选中的图填写「跨重启记录（秒）」。可设 1–86400 秒，默认 0 秒。需要在重启后复核固定周期、日历时段或日历内周期时，再填写「回放保留（秒）」并勾选「保留内置定时的回放样本」。独立 YAML、主配置 `workflow_set` 和版本化工作流 API 使用相同字段。以下是固定周期图的配置片段。

```yaml
interval_seconds: 30
replay_ttl_seconds: 120
history_ttl_seconds: 3600
persist_schedule_samples: true
```

在「工作流 → 调试 → 执行记录」或「脚本工作室 → 历史 → 最近执行与隔离回放」切换到「跨重启记录」。工作流页可按图 ID、记录 ID、来源和成败筛选。摘要包含生成的记录 ID、图版本、接收和完成时间、来源、成败及步骤结果。手动、HTTP、MQTT 与告警只留摘要，原始事件 ID、业务载荷、自由格式错误、动作回执和脚本中间结果均不写入。定时样本仅含调度时间、日期、补偿标记和原滞回状态，用于复核原图版本与事件时间。

通过编辑认证从同源调用 `GET /api/workflow` 读取 `history_persistence` 与 `retained_history`。带 `replay` 的记录可用 `record_id` 提交 `POST /api/workflow/graphs` 隔离回放，例如 `{"operation":"replay","id":"temperature","record_id":"ABCDEFGHIJKLMNOPQRSTUVWXY2","revision":2}`。`record_id` 与内存回放的 `event_id` 互斥。回放沿用版本和 TTL 校验，返回步骤轨迹和 `side_effects: false`。

每实例保留至多 64 条、128 KiB 磁盘 JSON，优先淘汰最老记录。摘要和样本均使用原绝对到期时间，删除、撤销授权、缩短 TTL 和版本淘汰时清理。到期样本移除后，摘要可继续保留至自身到期。归档随正常退出刷盘。运行时至多合并约五秒写入，异常中断可能丢失合并窗口内尚未写入的记录。未开启时没有额外持有的文件句柄或定时器。已开启但没有记录时不运行归档定时器。归档写入与工作流共享状态同步，媒体不参与这条路径。

数据写到网关配置同目录下的 `.streambridge-workflow-runs-<配置文件名>.json`，并使用同名 `.lock` 文件独占。配置目录需要可写并在素材根目录之外。Linux 和 macOS 的文件权限为 `0600`，Windows 通过目录继承 ACL 限制到服务账号及部署管理员。独立 `edit`、Lite 与 Lite-Web 不加载归档。发现权限、损坏文件或锁冲突时页面提示不可用，输入与媒体服务继续运行。写入失败时页面提示风险，运行中每隔约 30 秒重试，正常退出再尝试刷盘。停用归档若暂时无法删除旧文件，会在清理成功后释放锁。需要处理残留文件时，先停止持有该配置的进程。

## 持久化与资源

工作流定义及最近的版本保存在网关配置旁的 <配置文件>.streambridge-workflows.json，首次成功保存时创建。Linux 和 macOS 上，文件权限限制为所有者读写。Windows 上使用受限部署目录的 ACL。配置需要在工作台服务进程可写的目录。站点备份可单独纳入此实例文件。工作流定义可能包含固定业务值，请避免存放密码、登录码或访问令牌。执行日志不保存事件载荷和变量值。定义历史与 YAML 配置历史分别保存。

每实例最多 8 个工作流，每图 24 个节点。固定动作参数最多 4 KiB，事件最多 16 KiB。图定义请求最多 128 KiB，当前定义与最近 8 个定义版本合计最多 1 MiB，超限优先淘汰最老的历史。正式执行与既有手动动作共享 1 个并发槽和 128 条历史。去重窗口 10 分钟，最多记住 4096 个事件。图动作共享一次 3 秒上下文预算，每图冷却时间可设为 0–3600 秒。正式执行按接收时的定义版本完成，暂停阻止读取新状态的后续执行。

随网关启动时读取定义。只有存在已启用的自动触发或待防抖事件时才运行一个调度协程和一个唤醒定时器，空闲即退出。每图保留至多一个 16 KiB 事件。只在实际重试时创建短退避定时器。调度复用网关状态快照，独立于每帧处理和媒体订阅。跨图复用目前限于已保存的脚本步骤。

### 私有文件备份与停用

同实例迁移前暂停上游投递，正常退出网关和独立编辑器。按需备份下表中的正式文件，连同主配置和独立工作流部署文件一起保管。恢复时先核对配置名、工作流版本、系统时间和目录权限，再启动一个实例。图定义和变量快照可含业务原文，备份应限制访问。导出单图、整组 YAML 或方案包均不携带运行时回执、归档、调度游标或变量快照。

| 文件（以 `gateway.yaml` 为例） | 备份、恢复和删除边界 |
| --- | --- |
| `gateway.yaml.streambridge-workflows.json` | 工作流定义、最近版本和部署记录。单独恢复旧文件可能重新启用已取消的动作，恢复后先核对启用状态和目标授权。 |
| `.streambridge-workflow-delivery-gateway.yaml.bin` | 仅含摘要、绝对期限及状态。停用仍按原期限去重。丢弃或回滚会遗漏最近的已受理事件，恢复投递前核对窗口内的业务结果，尤其是 `uncertain`。 |
| `.streambridge-workflow-runs-gateway.yaml.json` | 执行摘要与可选定时样本。恢复时按现有版本和保留策略裁剪。清空归档会失去相应的跨重启回放，入站去重独立保留。 |
| `.streambridge-schedule-gateway.yaml.json` | 仅开启补偿才写。无匹配游标时从当前计划开始，恢复旧游标可能重复补偿。超大、非私有或链接文件会阻止更新，需停机核对并处理后再恢复定时派发。 |
| `gateway.yaml.streambridge-variables.json` | 业务值、修订、留存策略及选中的历史。停用并启动后校验完整快照再清除。历史策略等语义无效时保留异常快照并报告不可用。 |

变量快照、入站回执和执行归档旁的 `.lock` 是实例锁，`.pending` 是未提交的暂存文件。备份只收正式文件。运行时保留锁文件，恢复时不要把暂存文件改名为正式文件。首次提交中断、只留下暂存文件时，下一次 Standard `run --web` 启动会在持锁后检查并清理，即使已停用该功能。权限异常、链接或超过对应上限的暂存文件会保留待处理。锁冲突时先确认原实例已退出。清理在线数据后，旧备份中的内容仍需按保留期限单独处理。

### 自定义变量命名空间

Standard 使用 `run --web` 时，在「变量中心 → 命名空间设置」新增。也可在网关主 YAML 顶层声明，或通过同源认证 `POST /api/save` 提交 `GET /api/config` 读取的文档和修订号，修改其中的 `config.variable_namespaces`。

```yaml
variable_namespaces:
  - user.line1
  - user.plant
```

最多声明 16 个不重复的自定义命名空间。`user.` 后使用 1–32 位标识，首位为小写字母，其余可为小写字母、数字、短横线和下划线。内置 `web`、`camera`、`business` 始终可用，省略变量命名空间时使用 `web`。Lite 和 Lite-Web 拒绝非空声明。

保存后重启网关，新域才出现在变量中心、工作流和脚本工作室中。`GET /api/config` 中的 `active_variable_namespaces` 是当前可用的自定义域，省略表示没有可用域。`config.variable_namespaces` 是磁盘声明。老客户端保存时省略该字段会保留原声明，显式提交 `[]` 表示移除所有自定义域。

可向 `POST /api/variables` 指定 `namespace: "user.line1"`，也可在工作流赋值节点或滞回节点选择该域。在滤镜文字、数值组件、画质增强和出现规则中使用 `user.line1:temperature` 形式。包中的滤镜及工作流仍引用原域名，导入前在目标实例声明所需域并重启。变量值和历史随目标实例的私有快照管理。

集成账号须逐个授权完整的 `namespace:key`，滞回键须同时获得读和写。工作流的所有分支都按固定目标核对。MQTT 写入自定义域须绑定具备工作流和变量授权的集成账号。允许访问一个域的特定变量仍需要为同域其他变量各自授权。

停用前，在运行工作台移除滤镜、条件和工作流引用，删除域内变量或等待其到期，并关闭域的历史留存。若集成账号仍授权该域，先更新账号文件并重启，然后移除 YAML 声明。通过工作台保存、历史恢复或 YAML 模板导入移除后，变量 API 和工作流写入立即停用该域，重新声明仍需重启。运维直接编辑 YAML 时先做同样的清理并重启。已有快照或工作流引用未知域时，需恢复原声明并启动清理。独立 `edit` 有自己的内存变量，存在快照时请用持有快照的运行工作台停用。

部署过工作流的实例还需清理原始 `workflow_set` 或 `workflow_set_file` 中的域引用。即使在 Web 已删除相应工作流，启动、配置预检和保存仍会检查这份声明。原始修订已移出版本历史时，网关重新解析部署文件，保留 Web 上较新的修订。

新增的域共享原有变量条数、字节数、TTL 和历史上限。每个空域只增加少量配置、授权元数据和一个用于退出观察的信号通道。无每域常驻协程、文件或定时器，媒体路径继续复用既有变量通知。

### 变量持久化

变量默认仅存于内存。Standard 使用 `run --web` 时，可在「变量中心 → 持久化设置」打开「重启后保留变量」。保存后会显示当前运行状态和重启提示。也可在网关 YAML 顶层写入 `variable_persistence: true`，或通过认证配置 API 读回配置修订后，将 `config.variable_persistence` 设置为 `true` 并提交 `POST /api/save`。在工作台或 YAML 中设为 `false` 即停用。两种修改将在下次随网关启动工作台时生效。省略时沿用旧的 `STREAMBRIDGE_PERSIST_VARIABLES=1`，其他情况关闭。独立 `edit` 可保存设置并使用各自的内存变量。Lite 和 Lite-Web 支持省略或显式关闭。

快照写入 `<配置文件>.streambridge-variables.json`，提交先写同目录暂存文件并刷盘，再原子替换。启用时占用同目录空锁文件及一个打开的目录句柄。首次写变量或为一个命名空间开启历史留存时创建快照。配置目录需可写并独立于素材目录。Linux 和 macOS 的快照、锁和暂存文件为 `0600`。Windows 应给配置目录设置继承 ACL，仅允许运行账号和部署管理员访问。服务启用期间请保留锁文件。一个运行实例独占快照，另一个实例的变量接口会显示不可用，媒体服务可继续运行。快照含业务值，按敏感运行数据管理。脱敏 YAML 模板可迁移实例级开关，方案包保留目的实例的设置。快照值和命名空间留存策略保存在实例私有快照中。

所有命名空间共享 2048 项和 1 MiB 活跃用量，单项上限 4 KiB，有效期上限 24 小时。快照上限 2 MiB。恢复保留修订水位和原绝对到期时间，跳过已过期值。工作台启动后重写绑定的动态文字素材。

变量 HTTP 写入在启用快照时共享一组处理中和一组待处理事务，每组最多 16 请求。首个请求立即竞争事务锁。当多个写入已在等锁时，按入队顺序在一个快照中提交。CAS 校验包含本组中在前的成功操作。容量满返回 HTTP 429。开始提交前取消的请求会跳过，提交期间断开可能已落盘。只有快照成功的批次才公开新值和历史，之后按顺序更新出现规则与动态叠字。快照失败时保留前一次成功提交的值和修订。工作流节点和历史留存开关使用同一事务锁，仍独立提交。无凑批延时、持久化协程或定时器。批次准备阶段最多复制 2048 个活跃索引项和 128 条历史元数据，已有值的字节共享至成功提交或放弃。

#### 按命名空间保留变更历史

各命名空间的历史留存默认关闭。Standard 网关启用变量快照并重启后，在「变量中心」选择命名空间，打开「最近变更 → 重启后保留此命名空间历史」，窄屏先进入「历史」页签。确认后立即生效。从开启后产生的新增记录开始留存，重开时同样以本次确认为起点。记录可能包含曾经的值，即使相应变量已删除。历史和活值一同原子提交。重启后保留记录的原时间和 TTL，观察游标随新实例重新生成。历史 TTL 和容量限制在读取、修改及恢复时生效，下一次成功写入同步清理快照中的旧记录。关闭留存立即移除该命名空间的归档，内存中尚有效的变更可继续观察至自然淘汰或重启。

编辑账号可从同源向 `POST /api/variables` 提交 `{"operation":"history_persistence","namespace":"business","enabled":true}`。响应返回 `namespace` 和 `history_persistent`。在 `GET /api/variables?view=namespaces` 的对应命名空间与 `view=changes` 也可读回。变量快照未开启时返回 HTTP 409。集成账号只能按各自的变量授权读写，列举历史、读取命名空间留存设置和调整留存均需工作台编辑权限。网关 YAML 负责启用实例快照，命名空间留存由工作台或此 API 配置。

#### 停用整个实例的变量快照

在 YAML 顶层设置 `variable_persistence: false` 并重启网关后，工作台持锁清除整个实例的有效快照和中断写入的暂存文件。清理后重新启用从空状态开始。权限、路径或快照损坏时，设置页显示「快照不可用」。先停止使用同一配置的进程，再按敏感数据处理规则转移异常文件、修复权限或移除残留，随后重新启动。变量读写、按前缀查键和变更观察见[操作说明](operations.md#滤镜与动态叠加)。

## 本机回归

2027-01-02，外置适配器的本机验收覆盖 Standard、Lite、Lite-Web 定向 race，工作流编辑器 vet，以及 Windows amd64、Linux ARMv7、macOS arm64 交叉构建。Linux amd64 上运行以下检查。

~~~sh
go test -race -count=1 -run '^TestWorkflowAdapter' ./internal/editor
go test -run '^$' -bench '^BenchmarkWorkflowAdapterRead$' -benchmem ./internal/editor
go build -o /tmp/streambridge ./cmd/gateway
STREAMBRIDGE_TEST_ADAPTERS_ONLY=1 node scripts/workflow-smoke.cjs /tmp/streambridge
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python -m unittest discover -s tools/telemetry -p 'test_*.py' -k status -v
~~~

- Chrome 1366、390、320 px 各验证五路合成状态、键盘或触摸、筛选、旧快照、长整数、坏文件恢复、定时与手动刷新、展开项保留。每个视口发起三次读取，折叠后推进浏览器时钟 46 秒，额外请求为零。Python 状态专项 13 项通过，含四类快照与实际 Standard 进程返回值逐字段核对。
- 完整 `workflow-smoke.cjs` 在首次运行的网关重启环节遇到进程提前退出，同一二进制完整复跑通过桌面与手机流程。首次退出原因待定位。
- Intel Core i7-10700K、Go 1.27.5、`GOMAXPROCS=3`，三次热文件读取基准。单路 22.1–22.5 µs、9104 B、146 次分配。32 路 420–422 µs、约 159 KiB、3897 次分配。计入目录校验、读文件、字段与健康状态校验。HTTP 序列化另测。
- 同机 Standard、`GOMAXPROCS=2`、按需输入空闲。四类 Python 状态写入器各八路，每约 1.03 秒通过同一 HTTP 连接查询全部 32 路，连续 150 次逐字段匹配。响应 11555–13539 字节，往返耗时中位 1.95 ms、P95 4.09 ms、最大 6.94 ms。网关累计 CPU 290 ms，RSS 从 25956 KiB 到 32668 KiB，连接关闭 20 秒后 32672 KiB。私有驻留页从 25156 到 31212 KiB，FD 从 8 到 9 再回到 8。
- 同配置另跑 110 次并取网关资源值。GC 3→8 次，最近 GC 活堆 5.13→5.38 MiB，第 30 次起为 5.34–5.38 MiB，运行时总量 16.6→21.1 MiB，协程 11，线程 7→8。空闲十秒时 RSS 32112 KiB，匿名驻留 13.71 MiB。两组短测均观察到工作集保留，长期趋势、真实业务流量和 Windows 原生 ACL 及资源回收待验。

2027-01-02，Linux amd64 的 `TestWorkflowCalendarLiveMatchesPreview` 对比预览、实际调度和执行历史，覆盖纽约夏令时跳时与回拨、豪勋爵岛半小时回拨、上海跨午夜和有限日期结束后的协程回收。`TestWorkflowCalendarRecoveryDuringRepeatedHour`、`TestWorkflowScheduleCheckpointRetirement` 与 `TestWorkflowCalendarHotPublishRetainsOneTimerAndCurrentCursors` 核对重启去重、检查点清理保护和热发布。Standard、Lite 和 Lite-Web 定向 race 通过。`BenchmarkWorkflowCalendarBeforeDeadline` 在到期前每次检查约 8.9–9.1 ns，0 B/op、0 allocs/op。此项仅测共享协程提前唤醒时的判断，不含实际动作。`scripts/workflow-smoke.cjs` 以本机 Standard 进程和 Chrome 1366、390 px 核验 UTC 计划、规则时区和结束状态，三种时间触发均核验跨进程重启和暂停清理。现场节假日规则、设备时钟校正和实际业务动作待验。

2027-01-02，Linux amd64 执行 `go test -race -count=1 -run 'Test(Variable|Variables|Workflow|History|YAMLTemplate|IntegrationAccount|MQTTWorkflow|Bundle|InlineWorkflow|ConfigTemplate|AppearanceCondition|RequiresRestart)' ./internal/editor ./internal/config ./internal/automation ./internal/app ./cmd/gateway` 通过，Lite 和 Lite-Web 按 `TestVariableNamespace*` 等定向回归通过。覆盖域声明、旧客户端保存、授权、滞回、隔离回放、快照兼容、恢复和移除时长轮询退出。`scripts/variable-persistence-smoke.cjs` 在本机 Standard 网关和 Chrome 1366×900、390×844 验证新增、保存、重启前拒写、重启后工作流与脚本选域、精确整数持久化、非空域删除保护，以及删除后立刻撤权和同名重加再次重启。Windows amd64 已交叉构建，现场账号和文件权限待验证。

2027-01-01，Linux amd64 临时目录复现并修复停用时误删历史策略无效的变量快照、回执及执行归档首次提交中断后遗留暂存文件、清理回执时误用归档容量上限，以及调度检查点覆盖非私有文件。`go test -race ./internal/editor ./internal/automation -run 'Test(VariablesPersistence|VariablesHistory|Workflow(Delivery|History|ScheduleRecovery|CalendarIntervalRecovery|InputReceipt|Receipt))' -count=1` 通过。覆盖本机文件与模拟中断，硬件断电和 Windows ACL 需在目标环境验证。

2027-01-01，`TestWorkflowDelivery*` 定向 race 覆盖同一请求并发、动作前和动作后写盘失败、防抖取消和替代、授权收回与账号轮换、HTTP 与绑定 MQTT 去重、文件损坏及独占锁、容量、过期和空闲回收。`scripts/workflow-smoke.cjs` 用本机 Standard 网关与 Chrome 1366×900、390×844 验证勾选和保存、YAML 往返、正常重启后成功和失败重投，以及在防抖期间强制终止进程后再次启动，核对 `uncertain`、未重排动作及待确认提示。运行该组浏览器用例可设置 `STREAMBRIDGE_TEST_WORKFLOW_HISTORY_ONLY=1`。硬件断电、现场存储和 Windows 实机权限待验证。

`BenchmarkWorkflowDeliveryDisk` 在 Linux amd64、ext4、i7-10700K、Go 1.27.5、GOMAXPROCS=2 上各跑 3 组、每组 20 次，每次依次同步写入待确认和成功两份快照。1 条时各组平均约 122–326 ms、4.1 KiB 和 61 次分配，256 条时约 120–374 ms、41.1 KiB 和 61 次分配。测量期间同机有其他负载，组间波动明显。此数值只覆盖快照编码、私有文件检查、文件和目录刷盘以及原子替换，业务动作、HTTP 和内存表遍历另计。原画转发路径不调用回执存储。

2027-01-01，`TestWorkflowReceipt*` 和 `TestWorkflowInputReceipt*` 回归覆盖执行中重复、失败、账号隔离、同 ID 不同载荷、重复字段、取消、替代、去重过期和后到完成。独立 Standard 进程与本机 AMQP 和 WebSocket 假端复现损坏的首次执行回复，成功重投只执行一次，失败消息拒收，换内容不继承确认。`BenchmarkWorkflowReceipt` 在 Linux amd64 i7-10700K、Go 1.27.5、GOMAXPROCS=1 上以 1 KiB 载荷、空动作各运行 3000 次、三组。回执增加 48 B 和一次分配，重复查询为零分配。未跟踪执行 0.92–1.31 µs，跟踪执行 3.19–3.39 µs，重复查询约 2.30 µs。该微基准使用单个活跃去重项，未计 HTTP、业务动作和高占用去重表。[测试命令](../tools/telemetry/README.md#rabbitmq-工作流输入和变量发布)

2027-01-01，`TestVariablesHistoryPersistence*`、`TestVariablesHistoryRejectsInvalidSnapshots` 与 `TestVariablesHistoryPolicyRequiresPersistentOwnerAndWakesObservation` 涵盖按命名空间开启、关闭和重开，写入失败回滚、容量淘汰、停机期间到期、异常快照拒绝、权限与观察唤醒。Standard、Lite 和 Lite-Web 的变量定向 race 及 vet 通过。`scripts/variable-persistence-smoke.cjs` 在本机 Standard 网关和 1366×900、390×844 Chrome 上验证键盘与触屏、策略同步、观察期间重启与重连、精确大整数、清除归档和命名空间隔离。Windows amd64 已交叉构建，安装包、实机 ACL 和部署另验。

`BenchmarkVariableSnapshotIncrement` 在 Linux amd64、i7-10700K、Go 1.27.5、GOMAXPROCS=3 上使用一个活跃计数器和已满的 128 条变更环。每次持久化均包含编码、文件同步与原子替换。下表按次列出微基准结果。共享磁盘同步时间随负载波动，tmpfs 样本用于分离设备等待。历史留存沿用现有环和写入事务，空闲时无需额外协程或定时器。高频写入需计入同步提交期间其他变量操作的等待时间。

| 模式 | ext4，150 次 | tmpfs，500 次 | tmpfs 分配量 / 次 | 分配次数 / 次 |
| --- | ---: | ---: | ---: | ---: |
| 仅内存 | 654 ns | 849 ns | 152 B | 8 |
| 仅保留活值 | 57.7 ms | 27.3 µs | 1,886 B | 34 |
| 保留活值和历史 | 83.5 ms | 146 µs | 58,492 B | 423 |

`BenchmarkVariableSnapshotBurst` 在同一台机器的 GOMAXPROCS=2 下，比较已满历史环的八次串行计数与一次提交八次排队计数。包含同目录文件写入和同步，未计 HTTP、排队等待和叠字 I/O。磁盘数据为共享 ext4 上各 5 组及 tmpfs 上各 100 组，表中时间按每次计数折算，仅用于解释并发提交成本。

| 计数提交 | ext4 时间 / 写 | tmpfs 时间 / 写 | tmpfs 分配量 / 8 写 | 分配次数 / 8 写 |
| --- | ---: | ---: | ---: | ---: |
| 八次逐一提交 | 51.4 ms | 187 µs | 468,926 B | 3388 |
| 同组一次提交 | 7.13 ms | 19.7 µs | 80,419 B | 491 |

2027-01-01，`TestVariablesBatch*` 与 `TestVariableWriteBatch*` 覆盖慢磁盘期间并发读、CAS 顺序、超过队列限额、提交前与提交中取消、实际暂存文件冲突、观察游标及重启后的修订，核对失败时仅保留已提交的叠字值。`scripts/variable-persistence-smoke.cjs` 使用本机 Standard 进程和 1366×900、390×844 Chrome，注入列表 503、详情 JSON 断裂、POST 回包断裂或丢失、延迟回包覆盖和真实快照失败。八个并发 HTTP 计数期间分别丢弃长轮询回包和删除回包中的末条记录。两种视口均从同一旧游标续读，核对八条记录各出现一次、次序完整、当前值和草稿各自正确。Standard、Lite、Lite-Web 定向 race 与 vet 通过。Windows amd64 编辑器测试二进制完成交叉编译，实机批次时延、安装包和现场另验。

2027-01-01，`TestMQTTWorkflowPublishCalendarInterval` 使用 Standard 网关的真实调度器向回环 MQTT 假接收端连续发送两次，核对固定主题、触发来源、图版本、独立回执和暂停后移除调度。`TestWorkflowWebhookSpoolReceiptAndRevocation` 核对 Webhook 磁盘补发载荷、回执与撤销。独立 Standard 进程到 AMQP 假接收端的集成用例核对签名通知、HTTP 204 与 AMQP 回执、暂停及 30 秒空闲连接回收。复现 Go 验证可运行 `go test -race ./internal/editor ./internal/mqttclient ./internal/webhook -run 'CalendarInterval|WorkflowPublisherOnly|WorkflowWebhookSpool'`。Linux 本机验证和 Windows amd64 交叉构建通过。真实 RabbitMQ broker、安装包及部署另验。

2027-01-01，Standard 的 `TestWorkflowHistory*` race 回归核验了原版本回放、外部事件脱敏、同源与编辑认证、三种调度来源、容量上限、TTL 缩短、版本淘汰及文件清理失败后的重试。Lite 与 Lite-Web 通过工作流定向 race。`scripts/workflow-smoke.cjs` 在本机 Standard 网关与 1366×900、390×844 Chrome 上验证实际周期执行、正常退出后重启、工作流的归档筛选和两个工作区的隔离回放，核对变量与本次执行记录不变。Windows amd64 完成交叉构建。安装包、Windows 实机 ACL 与现场状态另验。

2026-12-31，`scripts/workflow-smoke.cjs` 在本机网关和 1366×900、390×844 Chrome 中使用实际执行记录验证工作流 ID、事件 ID 与来源、结果的组合筛选，刷新后筛选和当前隔离回放结果保留。`scripts/script-studio-smoke.cjs` 在同样视口验证变量中心显示「写入」和「读写」，并定位到已保存工作流的对应节点。`scripts/variables-smoke.cjs` 以模拟 API 核对无静态引用时的提示。`TestVariablesWorkspaceSummariesAndReferences` 验证引用限于对应命名空间且仅返回固定目标和滞回状态的元数据，涵盖受限账号拒绝。Standard 定向 race 及 Lite、Lite-Web 账号兼容检查通过。

2026-12-31，`TestWorkflowRestorePreviewIsReadOnlyAndMatchesRestore` 核对恢复预检的同源与编辑授权、持久文件不变、启停影响、共享脚本变更、过期修订拒绝和旧请求兼容。`scripts/workflow-smoke.cjs` 与 `scripts/script-studio-smoke.cjs` 使用本机 Standard 进程及 1366×900、390×844 Chrome，核对节点库搜索、撤销与重做、精确保留 JSON 草稿、自定 UTC 模拟时钟、下次调度预览、执行记录筛选、历史脚本差异和只读来源定位。两种视口还覆盖恢复启用预警、Esc 取消、保留草稿，以及确认期间并发发布新版本后拒绝恢复，核对新版本未被覆盖。Standard、Lite、Lite-Web 的定向 race、编辑器 vet 和 Windows amd64、Linux ARMv7、macOS arm64 交叉构建通过。安装包与现场验收另行记录。

2026-12-30，`TestWorkflowCalendarIntervalBoundaries` 与 `TestWorkflowCalendarIntervalOvernightAndDST` 覆盖时段边界、日期例外、跨夜与夏令时。`TestWorkflowCalendarIntervalRecovery` 和 `TestWorkflowCalendarIntervalRevision` 覆盖补偿与定义修订。`TestWorkflowCalendarIntervalReleasesWorkerAfterFinalDate` 用模拟时钟验证最后一个有限时段执行结束后释放调度协程及定时器，并保留上次结果。`scripts/workflow-smoke.cjs` 在本机 Standard 网关和 1366×900、390×844 Chromium 中验证编辑、模拟、YAML 往返、下次执行时间及触发后变量更新。实际停止并启动网关后，固定周期和日历内周期各自只补跑一次。Standard、Lite、Lite-Web 定向 race 和 Windows amd64 交叉构建通过。安装包、Windows 实机和现场业务待验。

2026-12-30，`TestWorkflowScriptReferenceCompiledProjectionAndLimits`、`TestWorkflowScriptReferenceExecutionAndHistoricalReplay` 与 `TestWorkflowScriptReferenceCancelsDebouncedCallerOnSourceChange` 覆盖引用校验、编译复用、隔离回放及待执行事件取消。`TestMQTTWorkflowBrokerToWebAndTTL` 的绑定服务账号用例使用回环 MQTT broker，经引用、滞回和出现规则写变量，校验精确保留 `9007199254740993`。`scripts/script-studio-smoke.cjs` 使用本机 Standard 进程及 1366×900、390×844 Chromium，覆盖来源选择、单步、模拟、启用、来源定位、YAML 下载/导入和无效来源拒绝。Standard 定向 race、Lite 与 Lite-Web 定向 race、Windows amd64 交叉编译通过。安装包和现场部署待验。

2026-12-30，Linux amd64 的 Standard、Lite 与 Lite-Web 定向配置/API 测试通过，Standard race 覆盖快照锁冲突、精确恢复、非法文件、提交失败回滚、停用清理、路径冲突与方案包隔离。`node scripts/variable-persistence-smoke.cjs <Standard 二进制>` 使用实际本机进程及 1366 px、390 px Chrome，检查设置回读、键盘确认与取消、需重启提示、跨进程保留绝对 TTL、独立编辑器隔离和重新启用从空状态开始。Windows amd64 构建通过，现场文件 ACL 和重启待验。

2026-12-26，Linux amd64、Go 1.27.5、GOMAXPROCS=3 下，`go test -p 1 -race ./internal/automation ./internal/editor -run Workflow -count=3` 通过。覆盖脚本语法与预算、时效边界、节点局部重试、去重、延迟事件取消、跨午夜和夏令时、告警触发、版本与样本隔离、空闲和关停回收。Lite 与 Lite-Web 的定向 race 也通过，Standard 功能按版本跳过。

`go test -p 1 -bench Workflow -benchmem -run ^$ ./internal/automation ./internal/editor` 在 i7-10700K 上测得脚本投影样本 15.18 微秒、5589 B 和 146 次分配，空闲告警边沿检查 22.91 纳秒、0 次分配。这是单次计算基准，整机 CPU、RSS 和低配长时间吞吐另行核验。

`scripts/workflow-smoke.cjs` 使用本机真实网关、临时认证、按需回环源和 Chrome 的 1366×900 与 390×844 视口，验证拖动和触控连线、键盘定位、四个脚本模板、错误行号、精确大整数写入、恢复版本、HTTP 末次防抖与幂等、回放隔离及周期触发后变量实际变化。2026-12-28 的回归同时覆盖 HTTP 工作流向 `business` 写入、Web 工作台读取、TTL 到期观察和热点动作。现场设备、消息中间件和实际视频联动另行核验。

## 服务账号与工作流版本

工作流保存时编译固定变量、录像目标与场景触发。服务账号触发场景需同时授权图 ID 与 scenes 中的源/滤镜/场景/模式。动作 ID 与时长由管理员保存的工作流确定。服务账号无权直接调用导演接口，也不能通过工作流查询、续期或取消场景。服务账号每次调用都按当前版本逐项检查授权，包含条件分支。重新保存或暂停时取消该图尚在防抖窗口的事件，已经开始的执行使用接收时的版本。动态变量映射的固定参数只接受 namespace、key、type、ttl_seconds，字段名使用小写且只出现一次。value 由 value_path 取值。

出现规则使用独立的 `appearances` 授权。上面的事件示例要求 `cam#wide/virtual-cam-wide/insert/trigger/alarm`。手动触发省略事件段，取消需单独授予 `cam#wide/virtual-cam-wide/insert/cancel`。每个授权还需配合该图的 `workflows`。将模板、规则、动作或事件名改为另一值时，需要相应授权才能接收新版本的事件。服务账号通过 `POST /api/workflow/input` 执行已获授权的图。
