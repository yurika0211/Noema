# 通话演练

用同一台 Noema 的两个浏览器或 HTTP 客户端，可以验证从邀请、接通到中途打断和挂断的全过程。识别输入、回答和字幕时长使用预设样本。没有麦克风、外呼、真实 ASR、模型回答、电话网络或音频上传。可选择让浏览器已安装的本地中文语音朗读合成回答。默认静音。

## 从 Web 使用

1. 启动 `-listen`。在 [/decisions](decisions.md) 选择关系，开启本地约定与通话邀请，保存。完成一次新的文字会话回合。邀请受静默、预算、冷却和完成时间限制。probe 不会完成模型回合。合成测试不需要真实供应商。
2. 在本地收件箱接受邀请，打开 `/calls`，输入相同的 BIND_KEY。核对会话、到期时间和时长预算，手动接通。另一端使用同一个密钥打开页面并刷新。只有同一服务进程的设备共享状态。
3. 选择「你好」或「继续聊」。发起端接收字幕，另一端可查看状态、打断或挂断。选择「模拟识别失败」会结束并提示回到文字对话。没有本地中文声音时仍可使用字幕。浏览器报告朗读失败或 15 秒未确认时结束并提示回退。
4. 点击「挂断」，再点「清除结束状态」。锁定或离开会清空本页密钥与字幕，停止本端朗读。发起端中途断流会终止通话。空闲时离开不代表全局挂断，仍受时长上限约束。

通话承接文字回合的会话与事件编号，演练台词不投递到模型、聊天日志、记忆账本或 SDK。回到首页仍按原有规则恢复该浏览器上次的文字会话。换设备时应先核对会话编号。未实现跨设备的文字历史自动迁移或双向语音转录。

## 授权和预算

邀请在投递时计费一次，接受及接通不会重复扣减。邀请有效期为发出后 1 小时，接通时原子写入 `consumed`，重启不能复用。每次限 1 至 300 秒、20 轮，时间包含等待。打断和断线不退回预算。达到时限、轮数用尽、停止服务、撤销授权、清除约定或移除邀请都会停止通话。每个控制请求和通话中的周期检查都会复核授权，包括静默时段。关闭后再开启不会恢复已撤销的授权。

仅邀请收件箱保存来源会话与事件编号。活跃通话仅在内存中维护编号、时限和轮次，结束时清除关联编号，保留结束原因和计数到清除、下一次通话或重启。原始邀请需在「约定与邀请」移除。撤回整个来源会话也会移除关联邀请并使其授权失效。请使用回环地址或受信任的 TLS，同一个 BIND_KEY 拥有完整控制权。

## HTTP

前缀 `/v1/calls`，仅使用 `Authorization: Bearer <BIND_KEY>`，不接收 URL 参数。POST 为单个 JSON 对象，上限 1024 字节。非法输入 400，状态冲突 409，接通凭据落盘失败 503。中断或请求结果未知时，先读取状态再决定下一步。

| 方法及路径 | 请求与行为 |
| --- | --- |
| `GET /` | 返回 `state`、`turn`、`seconds`、`remaining_ms`、`max_seconds`、`max_turns`。有未使用的有效邀请时附 `invitation`。活跃时附 `call_id`、`source` 及可用的 `session_id`。 |
| `POST /start` | `{"invitation_id":"…","seconds":60}`。只允许一个活动通话。 |
| `POST /turn` | `{"call_id":"…","turn":1,"phrase":"hello","local_voice":false}`。轮号从 1 开始逐次递增。只接收 `hello`、`continue`、`unclear`。 |
| `POST /playback` | 仅本机朗读模式接受 `{"call_id":"…","turn":1,"result":"done"}` 或 `failed`，仅限本轮。 |
| `POST /interrupt` | `{"call_id":"…","turn":1}`，回到等待输入。过期指令不会打断下一轮。 |
| `POST /hangup` | `{"call_id":"…"}`，立即挂断。 |
| `DELETE /` | 结束并清除本模块状态，邀请仍保持已使用。 |

状态为 `idle`、`listening`、`recognizing`、`speaking` 或 `ended`。仅 `/turn` 返回 NDJSON 流。每行有 `turn` 和 `type`。正常顺序为 `recognizing`、`recognized`、`speech`、`done`，中间两帧附 `text`。中断终帧为 `interrupted` 或携带 `reason` 的 `ended`。浏览器只在用户勾选且存在 `localService` 中文声音时提交 `local_voice: true`。

## 验证

```sh
GOWORK=off go test -mod=readonly -race -cover ./internal/decisions ./internal/calls
node --test apps/web/calls_test.js apps/web/decisions_test.js
```

两个独立 TCP 客户端覆盖并发接通、跨端打断、断流、超时和撤销。浏览器脚本测试使用模拟语音对象和分片响应。没有实机音频质量、真实 ASR/TTS 服务、Android 媒体、长时 Beta、真实成本或低打扰率结论。
