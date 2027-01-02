# 视频画布数据组件

Standard 可在滤镜模板或「场景编排」中添加「数据组件」图层。适合在直播画面显示设备读数、业务告警或状态。共享同一模板的输出都能看到这些数据，选择变量时应确认其值允许随视频发送和录像留存。

## 配置和预览

1. 在「滤镜模板」选择模板并添加数据组件，或在「场景编排」从数据组件向导新建。选择组件类型后设置内容与宽高、位置和透明度。可用像素或百分比锚点定位，按图层顺序应用，也可随场景切换、添加出现规则或编排位置与透明度关键帧。
2. 用「在变量中心查看」打开已填变量，选择数据类型、写入值并设置 TTL。在变量的引用区域可跳回常驻、定时或导演场景中的确切图层。也可用认证 API 或已获写入权限的工作流发布值。
3. 绑定目标，保存并应用后，在已应用预览检查实时值、遮挡和图层位置。定位参考网格提供静态示意，实时值由运行分支渲染。草稿试播和运行时变量缺失、过期或类型不符时显示占位符。持续生效的隐私遮罩应放在安全的后置层，导演会重新施加永久隐私层。

| 类型 | `widget.kind` | 变量值 |
| --- | --- | --- |
| 表格 | `table` | JSON 对象，例如 `{"温度":26,"风机":"运行"}`。按键排序，最多 12 行并受画布高度限制，单元格可显示字符串、数值或布尔值 |
| 折线图 | `line` | 至少两个数值的 JSON 数组，例如 `[18,20,24,19,26]`。保留最近 64 点，按数组顺序等距绘制并显示末值 |
| 仪表盘 | `gauge` | JSON 数值，例如 `26`。显示数值和半圆刻度 |
| 进度条 | `progress` | JSON 数值，例如 `65`。显示数值和水平进度 |
| 告警列表 | `alerts` | JSON 字符串数组，例如 `["室外温度过高","入口信号离线"]`。按数组序，前 12 项内的字符串可显示，行数受高度限制 |
| 二维码 | `qr` | 固定公开文字或 JSON 字符串变量，例如 `"北门值守"`。非空白，最多 96 个 UTF-8 字节。变量缺失、过期、类型或内容不符时显示占位 |

数值组件默认使用 0–100 刻度，可设 `min`、`max` 和 `unit`。条形或刻度达到上下限时夹紧，文字仍显示原来数值。`refresh_ms` 可取 500–10000，省略或填 0 为 1000 毫秒。值复制上限为 4096 字节，变量存储自身的命名空间、权限、容量和 TTL 仍适用。可引用内置 `web`、`camera`、`business` 或已声明的自定义命名空间。[声明与权限](workflows.md#自定义变量命名空间)

YAML 和配置 API 沿用同一结构。以下片段在输出中心下方显示进度条。

```yaml
filters:
  - id: facility-panel
    layers:
      - type: widget
        width: 240
        height: 96
        x_percent: 50
        y_percent: 94
        anchor: bottom
        color: '#52ddb5'
        opacity: 0.9
        widget:
          kind: progress
          variable: business:load
          title: 设备负载
          unit: '%'
          min: 0
          max: 100
          refresh_ms: 500
```

在「变量中心」选择业务命名空间，将 `load` 设为类型「数值」、值 `82`，并填写 TTL，例如 15 秒。认证 `POST /api/variables` 可提交同一个值。

```json
{"operation":"set","namespace":"business","key":"load","type":"number","value":82,"ttl_seconds":15}
```

需要中文时可使用设备上的 CJK 字体，或在图层内上传本机 `.ttf`、`.ttc` 或 `.otf` 并预览。也可在 `STREAMBRIDGE_ASSETS` 受控目录放置同名字体，再用 `font: panel.ttc` 引用。单个素材字体上限 32 MiB，每分支的显式素材字体合计上限 64 MiB。自动查找的系统字体或运维设置的 `STREAMBRIDGE_FONT` 可达 128 MiB，按需读取集合的首个字形面。找不到系统默认字体时使用简易字形，中文可能需要显式选用字体。字体资产的引用和删除保护沿用素材库。

### 二维码

将图层类型设为「数据组件」，再选择「二维码」。固定方式填 `widget.text`，变量方式填 `widget.variable`，两种方式选择其一。二维码宽高至少为 160×160 的偶数，使用黑白和四模块白边，无需字体。下面两个图层可分别按需使用。

```yaml
layers:
  - {type: widget, x: 24, y: 24, width: 192, height: 192, widget: {kind: qr, text: 北门值守}}
  - {type: widget, x: 240, y: 24, width: 192, height: 192, widget: {kind: qr, variable: 'business:public_code', refresh_ms: 500}}
```

在变量中心选择业务命名空间，用「字符串」写入 `public_code`。认证 `POST /api/variables` 可提交下列值。文字仅用于本机生成二维码。请使用允许被扫描、外发和录像留存的公开内容。请在最终输出扫码核验，下游裁剪、缩放、低码率、低透明度和遮挡均可能影响白边或模块可读性。

```json
{"operation":"set","namespace":"business","key":"public_code","type":"string","value":"北门值守","ttl_seconds":15}
```

## 运行时与资源上限

- 每个模板最多启用 6 个组件，合计不超过 512000 像素，含常驻、定时及导演场景。单个组件宽和高分别为 96–640 和 64–360 的偶数。Go 侧复用每层 RGBA 像素缓冲，满额约 1.95 MiB，字体、FFmpeg 和文件系统缓存另计。
- 动态组件只在显示值变化时重绘并原子替换进程私有的 PAM 图。FFmpeg 对动态素材按 8 Hz 实时读取，限制新版调度器提前读入旧画面。动态二维码默认每秒读取一次绑定值，配置可提高到每秒两次。固定二维码每次编码器启动只生成、读取一次 PAM 图，写出后即可释放 Go 像素缓冲和编码中间对象，固定图也无逐帧更新开销。两种方式都复用现有滤镜编码器，原画、未使用组件的模板、Lite 和 Lite-Web 没有这项图层开销。变量变动无需新拉流或重启编码器。同一来源与模板的观看者共享以上资源，空闲后关闭编码器、字体文件和私有素材。
- 数据过期后在后续源帧检查并清空。浏览器还需要经过图层读取、视频编码和预览缓冲，延迟可随帧率、编码队列和预览路径变化。以下示例的 TTL 和显示间隔不能用于时间敏感的联锁控制。
- 显式指定的字体缺失、渲染失败或解码出错时，沿用滤镜分支的停发及重试策略。Windows 读写冲突时，经 1 ms 和 3 ms 两次短暂等待重试替换图像。源画面经隐私遮罩保护的输出不会因组件出错而切回原画。启用额外组件的像素合成与临时文件 I/O 成本应在目标设备实测。

## 本机验收

| 范围 | 证据 |
| --- | --- |
| 配置 | `TestCanvasWidgetRoundTrip` 和 `TestCanvasWidgetValidation` 检查 YAML/JSON 回读、变量键、数值上下限、启用数量、合计尺寸、字体和表单错值 |
| 五类图层 | `TestCanvasWidgetsDynamicDecodedOutput` 用 384×256、10 fps 动态图样逐帧解码 64 帧 H.264。五种组件均有更新和过期的像素变化，每帧检查 PTS/DTS、画面移动和遮罩。单次启动并自动清理源订阅和暂存文件 |
| 二维码 | `TestCanvasWidgetQRRoundTripAndBounds` 和 `TestCanvasWidgetQRValue` 覆盖 YAML/JSON、动态输入及最小尺寸的独立扫码。FFmpeg 4.4.2 和 8.0.1 均通过 `TestCanvasWidgetQRDecodedOutput` 的 race 测试。用 ZXing 从 H.264 解码帧扫描固定中文与动态二维码，核对空值、出现、无效类型、再次出现和 TTL 清空五个阶段，各阶段连续至少三帧。61 帧均核对连续 PTS/DTS、移动图样和遮罩，单次启动并清理私有 PAM |
| Chrome 桌面与窄屏 | `TestCanvasWidgetBrowserAgainstLiveGateway` 创建并选择所有类型，保存和回读后保留选中层，进度条从空值到 82% 再到空值，变量与图层双向跳转。WebCodecs 桌面 42 帧，最长 144 ms。MJPEG 手机视口 21 帧，最长 382 ms。3 秒 TTL 后第四个空值帧分别在写入后 3.79 s 和 4.15 s。逐帧检查遮罩，每种视口一次上游 PLAY、一次编码启动，退出后无预览会话、编码分支或暂存图 |
| 二维码实时预览 | `TestCanvasWidgetQRBrowserAgainstLiveGateway` 验证固定和变量切换、中文输入、96 字节上限、撤销重做、实际 YAML、TTL、遮罩、同一编码进程和上游单次 PLAY，以及退出后的会话和 PAM 清理。FFmpeg 4.4.2 的桌面 WebCodecs 与手机视口 MJPEG 分别采集 42 与 21 个不同帧，最大间隔 133 与 376 ms。FFmpeg 8.0.1 分别采集 42 与 14 个不同帧，最大间隔 121 与 503 ms。3 秒 TTL 写入后首次空值为 3.385–3.486 s，后续四个连续空值帧中至少三帧的输入像素有变化。测试要求首个空值在写入后 4.5 s 内，相邻采样间隔小于 1 s |
| 场景编辑器 | `scripts/director-smoke.cjs` 在本机 Chrome 的真实编辑器和测试 API 上覆盖二维码向导、固定和变量切换、撤销与隐藏字体选项，以及整套场景编排布局。二维码媒体像素另由上述实际网关测试覆盖 |
| 虚拟源 RTSP 和音频 | `TestCanvasWidgetSolidSignalRTSP` 用 320×180 纯色信号加组件，解码 63 帧 H.264 并收到 310 个 G.711 A 律包。空值、25%、82%、到期各为 15、17、17、14 帧。2 秒 TTL 后约 2.40 s 显示首个空值帧。视频 PTS 最大间距 100 ms，音频 20 ms，两次实测墙钟最大帧间隔 103–182 ms，匹配到的 62 帧与邻近音频在 1.5 ms 内。每帧检查遮罩及退出后的虚拟源、编码与文件回收 |
| 微基准 | Linux amd64 i7-10700K，Go 1.27.5。240×120 折线、20 点两轮重绘 21.4–22.1 µs/op、2426 B/op、74 allocs/op。无变化且未到读取时间 11.1–11.3 ns/op、0 allocs/op。160×160 二维码、96 字节内容单核两轮重绘 0.635–0.637 ms/op、170896 B/op、4848 allocs/op，仅内容变化时重绘。基准范围是 Go 侧渲染和快路径，进程编码、磁盘和浏览器资源另测 |
| 裁剪与交叉构建 | Lite、Lite-Web 定向编译通过，依赖图不含 `golang.org/x/image`、QR 编码器及测试扫码库。Standard 通过 Windows amd64 和 Linux ARMv7 交叉构建，正式二进制只包含 QR 编码器 |

2027-01-02 修正 H.264 滤镜输出的标称帧率后，Linux Standard 和 Chromium 复验如下。时间从写入变量开始，TTL 为 3 秒，确认要求连续空值和画面变化。[帧率复现与验收命令](verification.md#滤镜帧率与组件过期)

| FFmpeg | 组件 | 桌面 / 手机帧数 | 最长间隔（ms） | 首空值（ms） | 确认空值（ms） |
|---|---|---|---|---|---|
| 4.4.2 | 进度条 | 42 / 21 | 134 / 383 | 3477 / 3494 | 3730 / 4243 |
| 4.4.2 | 二维码 | 42 / 22 | 134 / 373 | 3482 / 3719 | 3734 / 4472 |
| 8.0.1 | 进度条 | 42 / 21 | 121 / 358 | 3364 / 3353 | 3664 / 4053 |
| 8.0.1 | 二维码 | 42 / 21 | 122 / 358 | 3388 / 3373 | 3688 / 4072 |

本机复测可用 `go test -race -run '^Test(CanvasWidget.*|AssetReplacementLive.*)$' ./internal/config ./internal/filter ./internal/editor`。浏览器需要 Node.js、Playwright 和 Chrome，设置 `STREAMBRIDGE_WIDGET_BROWSER=1` 后执行 `go test -run '^TestCanvasWidget(QR)?BrowserAgainstLiveGateway$' -count=1 ./internal/editor`。微基准执行 `go test -run '^$' -bench 'BenchmarkCanvasWidget(Refresh|QR)' -benchmem ./internal/filter`。

本表使用 Linux、Chrome 和合成画面。Windows 原生字体和文件占用重试、ARM 长时资源、其他浏览器和原生手机、GB 与第三方接收端现场画面待实测。
