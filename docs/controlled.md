# 受控模型连接与单轮引用

默认 `NOEMA_ENGINE=sdk` 沿用锁定的 Lucky Agent SDK，`host_context`、`controlled_memory` 和审批回传仍是 false。`NOEMA_ENGINE=controlled` 选择同一版本依赖图中的 Lucky Agent 核心。适配器通过 `agent.NewWithDependencies` 注入会话、空工具注册表和限于本轮的流式提供器。它不挂接 vault、RAG、调度器或自动写入工具。两种模式不共用模型历史。

## 配置和验证

服务端设置 `NOEMA_ENGINE=controlled`、`NOEMA_MODEL` 和 `NOEMA_API_BASE`。使用 OpenAI 兼容的 Chat Completions SSE 端点，基址包含路径前缀，例如 `http://127.0.0.1:8080/v1`。只接受 HTTPS 或数字回环 HTTP。禁止 URL 内凭据、查询串、重定向和系统代理。`NOEMA_API_KEY` 只用于该端点的 Bearer 头。受控模式支持本机无密钥模型。提供者若需要凭据，请在进程环境配置。连接产品 API 仍需独立的 `NOEMA_BIND_KEY`。

`./scripts/noema-up.sh` 启动 Web 和 WebSocket。`bin/noema -capabilities` 只检查适配器选择，不能证明端点可用。CLI 单次 `-message` 仅发角色原则及本轮内容，关系未指定。Web 使用同源连接后可展开「仅本轮引用事实」，从检查页已确认的现实事实中勾选至多四条。角色与用户的原话分开列出。每次发送清空选择。剧场发送的台词及回复都标记为 fictional_scene，不能引用现实事实，也不能作为现实事实召回。切换模式清空勾选。模型会接收到这些内容，服务端无法撤回已交给模型的字节。仅使用可信端点。切换模式前请新开会话，受控会话前缀为 `ctx_`，目录为 `NOEMA_HOME/controlled`。

无需运行外部模型。在根目录以 Node 22、Playwright Chromium 运行

```sh
GOWORK=off go build -mod=readonly -o bin/noema ./cmd/noema
node scripts/verify-controlled.cjs
GOWORK=off go test -mod=readonly -race ./internal/transport ./internal/adapters/lucky
```

## 边界

- `chat.payload.memory` 是引用数组，条目只需 `subject_id`、`event_id`、`revision`、`consent_generation`。服务端在接受请求及发往模型之前校验同主体、来源版本、有效时间、现实域和事实属性。更正、撤回、过期、暂停关系或超出限额使选中引用的请求失败。无选择时不会自动搜索。授权不允许把推断或虚构场景当作事实。
- `noema.context.v1` 包含关系边界、来源和带主体的引用。序列化 JSON 上限为 4096 个 UTF-8 字节。超出直接拒绝，无截断。模型请求采用单独的原则、引用约束、结构化上下文以及原始 user 消息。引用视为不可信数据。请求不拼接旧会话、工具或检索命中。SSE 响应须有可见内容及 `[DONE]`，总流量限 4 MiB，可见内容限 256 KiB。
- 该模式为单轮文本，禁用辅助模型请求、工具循环和自动 Compact。原始对话及可能复述引用的模型输出仍受本地聊天存储策略约束。不要把默认 SDK 的会话切换到该模式来规避历史管理。协议重放只在 Noema 侧完成。
- #9 的上游 SDK 原生宿主字段、工具循环与 Compact 后保留仍待上游验证。#11 的逐轮选择只在明确切换到受控模式后生效。外部服务的计费、保留和上下文限制由提供者决定。
