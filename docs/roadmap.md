# Noema 路线与可验证边界

新增可选[受控模型连接与单轮引用](controlled.md)。下表涉及 SDK 的缺口均针对默认 SDK 路径。

编号按 [#16](https://github.com/yurika0211/Noema/issues/16) 的 HTML 阶段。表中「本地」指运行本仓库程序就能使用。涉及模型的能力以 `-capabilities` 为准。Web 是产品入口，`/trace` 和 `/inspector` 供开发者检查。

| 任务 | 本分支可验证的行为 | 入口和约束 | 仍需完成 |
| --- | --- | --- | --- |
| M0 · #4 #5–8 #17 | 已交付的文本链路继续使用。增量重放与游标同一快照，连接凭证不随内置 Web 页 URL 传递 | `scripts/noema-up.sh`，`internal/transport` TCP 测试 | 实机重启与真实供应商联合回归 |
| M1 · #18 | 复用 #37 的 Android 主题与三份共享 JSON，生成 Web、Compose 和 XML 的颜色、间距、控件与窄屏参数 | `python3 scripts/tokens.py --check`、`node scripts/check-noema-tokens.mjs` | Android 页面仍是文本壳。Web 与 Android 视觉验收分开 |
| M2 · #11 #19 | 按主体追溯、纠正与过期。单事件撤回和二次确认的整个会话撤回分开执行 | [账本检查](continuity.md)、[会话撤回](session-erasure.md)。会话清理覆盖协议重放、账本、索引和相应 Lucky 会话 | 外部服务商、独立原生记忆、备份等副本仍要单独管理 |
| #9 #10 #12–14 | 可选受控模式使用原有 Lucky 循环，限制单轮引用并标记虚构。剧场回复可主动送交审稿 | [单轮授权](controlled.md)、[共写审稿](approval.md)。仅本地 story.replace，须逐份批准 | 默认 SDK 的宿主参数、审批回传、工具循环及压缩后上下文、UI 增量仍待上游 |
| M3 · #15 #20 | 默认关闭的到期约定、本地收件箱、预算和静默时段。按完成的聊天或活动事件产生候选，显示移除历史后的同条件选择 | [约定与邀请](decisions.md)，`/decisions`。活动和对话只传事件编号、类别和时间 | 长期愿望、通用兴趣图和真实用户低打扰评估 |
| M4 · #21 | 提名、选择、索取授权副本、逐章消费、暂停续读、观点与位置证据 | [作品手记](activity.md)，`/activity`。仅本地规则，支持 TXT、受限 EPUB、HTML 离线快照、PDF 导出文字 | 原始 PDF、授权在线资源、模型阅读和跨模块长期观点共享 |
| M5 · #22 | 可控的原创三幕文字剧情，当前场景决策与存档恢复、故障停机 | 同一作品页，内置引擎直接提供已观察文字 | 外部游戏适配、桌面控制须先满足 #12，并有合法测试资源 |
| M6 · #23 | 作品进度、独立观点和带 AI 标识的本地草稿 | 仅为本地文件，不发送 | 平台规则确认、独立账号授权、同步冲突、公开发布审计、真实媒体播放进度与研究图谱 |
| M7 · #24 | 冷却和预算内邀请、接受后单次接通、跨端打断、识别失败回退文字 | [通话演练](calls.md)，预设识别样本与可选本机朗读 | 实时音频、真实 ASR/TTS、跨设备媒体链路和长期 Beta |
| #33 | 保留静态剪影，沿用 #36 资产分工 | 不下载模型提供的路径，不在公开仓库添加私有资产 | 等待可发布的角色包、清单、许可与静态回退资源 |
| #25 #26 | 合成场景覆盖不同观点、历史消融、分章恢复、原创剧情、低打扰、资源与重试边界 | 下方测试与各模块文档记录边界 | 真实供应商、外部平台、外部游戏及长期行为的效果和成本没有经过这些测试 |

## 从启动入口验证

```sh
export GOWORK=off
go mod verify
go vet -mod=readonly ./...
go test -mod=readonly ./...
go test -mod=readonly -race ./...
go build -mod=readonly -o bin/noema ./cmd/noema
node --test apps/web/*_test.js
python3 scripts/tokens.py --check
node scripts/check-noema-tokens.mjs
go test -run '^$' -bench ReplayTail -benchmem ./internal/eventlog
```

Linux 和 Node 22 下，构建后运行 `node scripts/verify-restart.cjs`。脚本使用临时 HomeDir、随机密钥和回环 HTTP 合成端点，启动三次实际二进制，经过 SDK 流式回合、重启与重放，检查序号、双主体归属、会话擦除和重启拒接。另运行 `node scripts/verify-controlled.cjs` 检查受控模型、重放隔离、剧场共写、审批、通话和 CLI 拒接。不会访问真实模型。

Linux 有 Node 22、可由 Node 加载的 Playwright 和 Chromium 时，运行 `node scripts/smoke.cjs`。它使用独立临时状态和随机连接密钥，调用 `scripts/noema-up.sh` 的 probe 模式，从窄屏浏览器检查重连、诊断、主体切换、索引、约定和原创故事。然后通过同一进程的 HTTP API 读一章、暂停，重启为 `bin/noema` 后继续，检查提醒没有重复。旧事件和短文均为合成样本。计时基准只度量指定函数，不外推到模型、磁盘或网络时延。

## 数据与访问范围

- 单实例、单 owner，明确配置独立的 HomeDir 和状态目录。服务端密钥授予全部本地数据权限。开发者页不提供独立的管理员身份隔离。仅在受信任的本机或 TLS 下使用，不要在代理中记录鉴权头、WebSocket 子协议或旧版 URL 参数。
- 修改 `apps/tokens/{colors,space,components}.json` 后运行 `python3 scripts/tokens.py`，提交同步生成的 CSS、XML 和 Kotlin 声明。保留 #37 的跨端校验与原始主题。
- 账本、作品和本地偏好分别保存。账本撤回不会删除作品副本。关闭约定后不再采集新事件，清除后的短期额度和冷却边界见 [决策文档](decisions.md)。请只提供允许本地保存的内容。
