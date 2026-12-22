# FreeRTOS 精简转发原型

适合已有摄像机 SDK 或协处理器能提供完整 PS 帧的板卡。将 `ps_rtp.c` 与 `ps_rtp.h` 加入固件即可使用 C11 分片核心。输入为同一帧的只读分段，输出为每个目标独立的 RTP 包。核心只用调用者提供的内存，无堆分配、隐式全局状态和网络依赖。

## 接入

1. 每个源由单一任务持有一个 `sb_scratch` 和静态 `sb_target[]`。目标先清零，再设置协商的 `payload_type`、`ssrc`、起始 `sequence`、`try_send` 和 `context`。同一组目标串行调用，回调期间禁止重入或修改目标数组。
2. 上游封装每个视频或音频访问单元，按顺序提供 `sb_span[]`。填写 90 kHz PTS 的低 32 位、`video` 和 `random_access`。仅带必要参数集且可独立解码的视频帧可置 `random_access`。重连或输入断点置 `discontinuity`。调用 `sb_fanout(&scratch, 1400, targets, count, &frame)`，负载上限可按路径 MTU 下调至 1–1400 字节。每帧已封装 PS 上限 8 MiB，全部分段需在调用期间有效。
3. 回调将包复制到本目标的固定缓冲池，用 `xQueueSend(queue, &slot, 0)` 投递槽位索引，由发送任务释放。池满或队列满时归还未投递的槽位并立即返回 `false`。核心将在下一次回调前复用包内存。阻塞式 socket 写入应留给独立发送任务。每个包包含 12 字节 RTP 头，TCP 适配器另加 RFC 4571 长度前缀。
4. 拒绝某个包时，该目标的 `congestion` 加一，序号留下缺口，丢弃本帧剩余数据，直到下一可解码关键帧前跳过音视频并计入 `skipped`。其他目标继续接收。已入队的半帧可能仍在发送，适配器应及时丢弃过期积压。新目标和断点同样等待关键帧。`sb_fanout` 返回值表示输入是否有效，实际拥塞需检查各目标计数。

## 本地验证

在本目录运行，构建产物写入临时目录。

```sh
out=$(mktemp -d)
flags='-std=c11 -Wall -Wextra -Wconversion -Werror -pedantic'
gcc $flags -Os ps_rtp.c test_ps_rtp.c -o "$out/test"
"$out/test"
gcc $flags -O1 -g -fsanitize=address,undefined -fno-omit-frame-pointer ps_rtp.c test_ps_rtp.c -o "$out/san"
"$out/san"
core='-Os -ffreestanding -fno-builtin -fstack-usage'
gcc $flags $core -c ps_rtp.c -o "$out/ps_rtp.o"
gcc $flags $core -m32 -c ps_rtp.c -o "$out/ps_rtp32.o"
size "$out"/*.o
nm -u "$out"/*.o
cat "$out"/*.su
```

GCC 11.4 本机实测，单位为字节。`size` 的 text 含只读附加段。两种目标文件的 data 和 bss 均为 0，`nm -u` 均无未解析符号。

| 目标 | text | 分片函数栈估算 | 工作区 | 每目标 | 每帧描述 | 每段描述 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| x86-64 | 782 | 128 | 1412 | 32 | 24 | 16 |
| i386 仅编译 | 641 | 80 | 1412 | 24 | 16 | 8 |

例如 i386 的双目标、四段输入共需 1508 字节描述与工作区。另计源数据、任务栈、回调、发送队列和协议栈。双目标各配四个 1412 字节包槽另需 11296 字节。大帧会同步执行大量回调，持续吞吐和可用队列深度需在目标板上按峰值码率、调度和网卡实测。

主机普通测试和 ASan/UBSan 测试均通过。覆盖跨段、空段、边界整包、独立 PT/SSRC、16 位序号及 32 位时间戳回绕、视频末包标记、音频无标记、慢目标中途拒收与关键帧恢复、非法输入无副作用。8 MiB 合成字节流跨 2048 段，逐字节检查 5992 个 RTP 包。测试只验证已封装数据的分片语义。PS 封装、音视频编码、SIP/RTSP 会话和实际传输由外部提供。本机缺少 ARM 交叉编译器，FreeRTOS 调度、板上 RAM 占用、网络和端到端解码仍待实机验证。
