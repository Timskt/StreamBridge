# 出现规则的变量组合

Standard 版在出现规则的「变量条件」下支持比较、全部满足、任一满足和取反。可在滤镜模板、可调度图层和导演场景中配置，并用变量中心查看相应的值与历史。YAML、工作台配置 API 和模拟器使用同一条件结构。旧配置中的单项 `variable: {key, operator, value}` 可以直接读取。

## 配置

以下规则在工作日 09:00–18:00 生效。当摄像机在线，且温度达到 40 或湿度超过 80 时，显示该规则控制的提示。条件连续成立 500 毫秒才触发。条件解除、变量到期或离开日历窗口时，停止显示。

```yaml
appearance:
  id: heat-notice
  mode: variable
  debounce_ms: 500
  calendar:
    time_zone: Asia/Shanghai
    days: [mon, tue, wed, thu, fri]
    start: "09:00"
    end: "18:00"
  variable:
    all:
      - {key: "camera:online", operator: eq, value: "true"}
      - any:
          - {key: "business:temperature", operator: ge, value: "40"}
          - {key: "business:humidity", operator: gt, value: "80"}
```

在任意子条件外加 `not` 可取反，例如 `not: {key: "web:mode", operator: eq, value: "quiet"}`。每个节点只能是一个比较、一个 `all`、一个 `any` 或一个 `not`。分组至少含一项。整棵条件树最多 4 层、16 个节点，分组和取反均计入。变量名可用 `business:`、`camera:`、`web:` 或已声明的自定义域前缀，例如 `user.line1:`。冒号后的键名最多 128 个 UTF-8 字节。比较文本最多 256 字节。[声明与权限](workflows.md#自定义变量命名空间)

| 操作 | 成立条件 |
| --- | --- |
| `exists` | 存在有效且未到期的 JSON 值，含 `null`、对象或数组。省略 `value`。 |
| `eq`、`ne` | 比较布尔值和数字的 JSON 文本，或比较解码后的字符串。例如数值 `1.0` 的比较文本为 `"1.0"`。对象、数组和 `null` 无法进行此类比较。 |
| `gt`、`ge`、`lt`、`le` | 对实际的 JSON 数字进行精确大小比较。支持最多 64 字节、指数绝对值不超过 99 的数字字面量。JSON 字符串 `"40"` 无法用于数值排序。 |

缺失、到期、无效或无法用于当前操作的值按「未知」参与运算。只有整个条件最终为真时才触发。使用明确的布尔值或枚举值来表达停机、离线和禁用。

| 运算 | 真 | 假 | 未知 |
| --- | --- | --- | --- |
| `all` | 全部为真 | 任一项为假 | 其余组合 |
| `any` | 任一项为真 | 全部为假 | 其余组合 |
| `not` | 输入为假 | 输入为真 | 输入为未知 |

变量中心、API 或工作流写入变量时，受影响的活动分支按规则重新求值。每条规则同时跟踪所引用值中最早的到期时间。条件触发与生效延迟受防抖、编码切换和下一个随机访问帧影响。模板级开关始终保留底层隐私遮挡和几何处理。适用图层及更完整的恢复语义见 [场景导演](scene-director.md#出现规则与插播验收)。

## 模拟与状态

在工作台中展开「模拟触发」，按变量引用分别填写 JSON 样本。留空可模拟值缺失或到期。自动化客户端可使用认证的同源 `POST /api/appearance/simulate`，请求类型为 `application/json`。

```json
{
  "rule": {
    "id": "heat-notice",
    "mode": "variable",
    "variable": {
      "all": [
        {"key": "camera:online", "operator": "eq", "value": "true"},
        {"key": "business:temperature", "operator": "ge", "value": "40"}
      ]
    }
  },
  "variables": {"camera:online": true, "business:temperature": 42}
}
```

每个样本最多 4096 字节，整个请求最多 16 KiB。`variables` 仅含当前规则引用的键。单项比较还可用原有的 `variable` JSON 样本字段，两种写法择其一。需要检查日历时可添加 RFC 3339 格式的 `at`。响应的 `matches` 指示指定时间点的条件结果，模拟不写入变量或配置，也不回传样本。应用后的规则用认证 `GET /api/appearance?source=cam&filter=main` 查看。

## 本机验收

```bash
go test -race -count=1 -run '^TestAppearance' ./internal/config ./internal/app ./internal/editor
STREAMBRIDGE_APPEARANCE_BROWSER=1 go test -v -count=1 -run '^TestAppearanceConditionsBrowserAgainstLiveGateway$' ./internal/editor
go test -run '^$' -bench '^BenchmarkAppearanceGroup$' -benchmem ./internal/config
```

浏览器测试需要 Node.js、Playwright、Chrome 和 FFmpeg，可由 `STREAMBRIDGE_TEST_BROWSER` 指定 Chrome。2026-12-31 的本机 RTSP 假摄像机输出 320×180、10 fps 动态画面。桌面与手机视口均通过实际解码像素确认条件组合、变量到期、取反、播放中修改阈值、恢复原阈值以及逐帧遮挡。测试保存并重读 YAML，校验大整数，验证 320 像素布局、键盘取消、焦点恢复、变量详情跳转、单次摄像机 PLAY、单个媒体预览连接和停止后资源回收。

| Chrome 路径 | 解码帧数 | 最长帧间隔 | 变量触发到画面变化 | 4 秒 TTL 写入到画面恢复 | 修改 / 恢复阈值到画面变化 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 桌面 WebCodecs | 64 | 777 ms | 714 ms | 4691 ms | 747 / 701 ms |
| 手机视口强制 MJPEG | 38 | 1111 ms | 1062 ms | 5061 ms | 1079 / 1045 ms |

15 项 `exists` 的单组基准使用 Linux amd64 i7-10700K，在每次评估 0.90–1.21 µs 的测量范围内为 0 B/op、0 allocs/op。数值排序使用有界精确有理数，有单独的解析成本。上述证据来自工作区与本机模拟，安装包和现场接收端单独验收。
