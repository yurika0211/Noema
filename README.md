# Noema

独立产品入口。Lucky Agent 只作为进程内执行引擎，不复用它的工作台界面。

运行时和 Android 客户端在同一个仓库。第一期样品证明：独立 HomeDir、固定会话、文本流、取消、capability 报告，事件日志落盘重放，以及 `noema.v1` WebSocket。本地偏好、约定、作品手记与账本检查现已接入。默认 SDK 不注入产品关系或私密记忆。可选的[受控模型连接](docs/controlled.md)支持逐轮授权和来源校验。

[路线、依赖与验证矩阵](docs/roadmap.md) · [账本检查](docs/continuity.md) · [约定与邀请](docs/decisions.md) · [作品手记](docs/activity.md) · [共写审稿](docs/approval.md) · [通话演练](docs/calls.md) · [撤回整个会话](docs/session-erasure.md) · [角色包核对](docs/avatar.md) · [加速回放](docs/lab.md)

## 现状

- 适配层：`internal/adapters/lucky`
- 业务看到的引擎接口：`internal/engine`
- 产品协议：`internal/protocol`（不是 Lucky Agent 的 WS 字段）
- 接入层：`internal/transport`
- 事件日志：`internal/eventlog`（落盘到 Noema 自己的状态目录，`seq` 跨重启单调）
- Android 文本壳：`apps/android`
- Web 样品：`apps/web`（由 `-listen` 提供，不是 Lucky 工作台）
- 角色原则：`characters/hiori/SOUL.md`（初始化写入独立 HomeDir，不是逐轮注入）
- Estuary 契约：`docs/estuary-event.schema.json`。进程内双主体账本在 `internal/estuary`，由 `-listen` 打开，落在 `-state-dir` / `NOEMA_STATE_DIR` 的 `estuary/events.jsonl`。同一目录下 `estuary/index/<subject>.sqlite` 是按主体隔离的文本索引（Noema 自己的 sqlite 投影，不导入私有 estuary 模块）。不是第三个服务，也不把账本或检索结果注入模型。本地检查与检索可用。受控模式只引用明确勾选的事实投影
- 为什么嵌入 SDK、不起 Estuary 服务：`docs/adr/0001-embed-sdk.md`
- 回合观测：stderr 一行 `component=turn`，只有协议版本、session、run、client_request_id、状态、耗时、首段时间和字节数。不写对话正文
- 当前 SDK pin **没有** 宿主上下文、审批回传、`ui_delta`。对应方法返回 `unsupported`。

相关记录：[Issue #1](https://github.com/yurika0211/Noema/issues/1)

## 运行后端

变量名见 `.env.example`。不要把真实 key 写进仓库。

```bash
export NOEMA_API_KEY=...          # 模型供应商密钥。默认 SDK 的 live 模式必填
export NOEMA_BIND_KEY=...         # 必填。没有它 /v1/* 一律 401，loopback 也一样
export NOEMA_HOME=/var/lib/noema/owners/demo/characters/hiori/lucky-home
export NOEMA_STATE_DIR=/var/lib/noema/state   # 可选，默认 data/noema-state
./scripts/noema-up.sh
```

`scripts/noema-up.sh` 就是上面这条 `go run ./cmd/noema -listen`，默认 `127.0.0.1:8787`（可用 `NOEMA_LISTEN` 改）。没有 `NOEMA_BIND_KEY` 直接退出。`NOEMA_HOME` 含 `.luckyagent` 直接退出。`NOEMA_MODE=live`（默认）使用 SDK 时在没有 `NOEMA_API_KEY` 时退出，并提示改用 probe。`NOEMA_MODE=probe` 允许本地活动、约定、账本检查和协议回放，拒绝模型对话。请用独立测试目录，probe 的本地修改仍会落盘。

等价的手写命令：

```bash
GOWORK=off go run ./cmd/noema -listen 127.0.0.1:8787
```

`NOEMA_BIND_KEY` / `-api-key` 为空时 `-listen` 直接启动失败；运行时 `/v1/capabilities`、`/v1/ws` 返回 401，只有 `/healthz` 不鉴权。不要把 Origin 检查当鉴权，也不要为了本地方便留空 key。

模拟器连 `ws://10.0.2.2:<port>/v1/ws`。后端仍可只听 `127.0.0.1`，`<port>` 与 `NOEMA_LISTEN` 一致，默认 8787。

真机连接电脑时，优先使用 USB 调试端口转发或受信任的 TLS 代理。普通局域网直连需要监听手机可达的网卡。下面的临时示例会监听所有网卡，明文 WS 会传输密钥和内容，只能在受控测试网络中使用，并限制防火墙来源。

```bash
export NOEMA_BIND_KEY=...
export NOEMA_LISTEN=0.0.0.0:8787
./scripts/noema-up.sh
```

App 填 `ws://<电脑 LAN>:8787/v1/ws` 和同一把 `NOEMA_BIND_KEY`。通过 WSL 运行时还需确认端口能从目标网卡访问。仅监听回环地址时不能直接使用电脑的 LAN 地址。

另开一个端口做临时转发（例如本机曾把 8790 转到 8788）在那个进程退出后就没有了，不能当成启动方式。不要把 `NOEMA_HOME` 设成 `~/.luckyagent`，也不要把 `NOEMA_STATE_DIR` 放进 `NOEMA_HOME`（启动时会拒绝）。

只看能力面：

```bash
GOWORK=off go run ./cmd/noema -capabilities
```

## 事件日志

`internal/eventlog` 把可重放事件追加写到 `NOEMA_STATE_DIR/sessions/<session>.jsonl`：

- 每行一条记录，`seq` 在会话内单调递增，重启后从文件里的最大值继续，不从 0 开始。
- `owner + client_request_id` 的幂等记录一起落盘：相同输入复用同一 `run_id`，不同输入返回 `invalid request` 冲突。
- 重连只重放 `seq > last_seq` 的已持久事件，不会把同一句话打成新回合。
- `replay_complete` 是控制帧，不落盘、不占 `seq`：重连不会改写事件日志。
- 每条记录都是一个完整行；装载时末尾没有换行的崩溃残尾会被截掉，写入失败回退到上一个完整行且不推进 `seq`。
- 这是 Noema 自己的状态目录，不是 Lucky 会话 JSON，也不写进 Lucky HomeDir。

## 双主体事件账本

`internal/estuary` 按 `docs/estuary-event.schema.json` 把记录追加到 `NOEMA_STATE_DIR/estuary/events.jsonl`：

- 主体是 `user` 与 `character`（灯織 / `hiori`）。`session_id` 只是会话，不用作 `subject_id`。
- 同一轮完成的对话（协议 `done`）写两条 `namespace=event`、`kind=chat_turn`，共享信封里的 `event_id`、`session_id`、`seq`。用户记录只有用户消息，角色记录只有助手正文。
- 按 `subject_id` 读取不会带出另一主体的 payload。`provenance.fictional=true` 原样保存，可过滤，不会升格成现实。
- 协议重放仍走 `sessions/*.jsonl`。账本和主体索引都不进入 Lucky 上下文。`Search(subject_id, query)` 只查该主体的 sqlite；`provenance.fictional=true` 不进现实索引。开发者可纠正、过期或撤回，范围见 [账本检查](docs/continuity.md)。未接入模型召回。缺外部向量服务时用本地 hash embedder，`-listen` 不因此失败。
- 装载时截掉无换行的崩溃残尾。状态目录不能放进 Lucky HomeDir。

## Android

```bash
cd apps/android
cp local.properties.example local.properties   # 填 sdk.dir
./gradlew :app:testDebugUnitTest
```

客户端只消费 `noema.v1`。不接 `lh serve`，没有 Memory 图谱、Tasks、Skills、Cron。停止按钮才会取消当前回合。

`NOEMA_BIND_KEY` 存在 `EncryptedSharedPreferences`（`SettingsStore`），与后端是同一把 key；握手带 `Authorization: Bearer <key>`。

## Web 样品

`./scripts/noema-up.sh` 起来之后，浏览器打开它打印的地址，例如 `http://127.0.0.1:8787/`。页面在 `apps/web`，由同一个进程提供，不直连 `lh serve`。

WebSocket 地址默认指向当前页面所在的服务，路径为 `/v1/ws`。输入后端的 `NOEMA_BIND_KEY` 后点「连接」。内置页经 WebSocket 子协议传递密钥，不写入 URL 或本地存储。旧版查询参数仅兼容 `/v1/ws` 与 `/v1/capabilities`。新接口只接收 `Authorization: Bearer <key>`。

对话和剧场共用一个 session，分开保留尚未发送的草稿。切换时清空事实选择。剧场回合在 Noema 账本内标为虚构。默认 SDK 仍会沿用自身会话历史，只有受控模式会隔离模型请求中的过往台词。刷新后再次输入密钥，客户端带上保存的 session 和 `last_seq` 请求增量重放，不重复提交聊天。页脚提供 `/activity` 作品手记和 `/decisions` 本地约定。诊断页可进入 `/inspector` 检查账本。各页需重新输入密钥。

`apps/web/app_test.js` 覆盖发送、停止、游标恢复、旧连接隔离、重复正文和错误后恢复。浏览器及真实二进制的复测方法见[路线矩阵](docs/roadmap.md)。

立绘是占位，不是正式资产。表情和 OpenUI 不在这一页。页脚「诊断」进 `/trace`，只列本页签收到的 seq、type、run_id、event_id、时间。payload 只显示字段名和字节数，不铺正文。

## 模拟器一轮（历史实测范围）

2026-11-04 已用真实 provider 和 Node WebSocket 对 `127.0.0.1:8788` 跑过 `noema.v1`（当时 `8787` 是别的服务）。同一天 Android 模拟器连上同一套协议，见下面「Android 模拟器」。

下面仍是再跑一遍时用的命令。

```bash
# 1. 后端（loopback 也要 key）
export NOEMA_API_KEY=...
export NOEMA_BIND_KEY=dev-loopback-key
export NOEMA_HOME=$PWD/data/lucky-home
export NOEMA_STATE_DIR=$PWD/data/noema-state
GOWORK=off go run ./cmd/noema -listen 127.0.0.1:8787

# 2. 探活与鉴权
curl -s localhost:8787/healthz                                       # ok
curl -s -o /dev/null -w '%{http_code}\n' localhost:8787/v1/capabilities                          # 401
curl -s -H "Authorization: Bearer $NOEMA_BIND_KEY" localhost:8787/v1/capabilities                # capability JSON

# 3. 模拟器
cd apps/android && ./gradlew :app:installDebug
# App 设置里填 ws://10.0.2.2:8787/v1/ws 和同一把 BIND_KEY
```

验收要点（服务端五条和 Android 一轮已记下；重启后续 `seq` 另用本机合成端点验证）：

1. 发一条，正文流式出现。
2. 回合进行中 Stop，终态是 `cancelled`，不再补 `done`。
3. 杀 App / 断网重连后只重放已持久事件（`seq > last_seq`），同一句不会重跑。
4. 重启 `cmd/noema` 后重连同一个 session，`seq` 继续而不是归零。

### 已实测到哪一步（2026-11-04）

这一栏分开写，避免把没跑的当成跑过的。

**真跑过（真实二进制，不打 provider）**：

```bash
export NOEMA_HOME=/tmp/noema-probe/home
export NOEMA_STATE_DIR=/tmp/noema-probe/state
export NOEMA_BIND_KEY=probe-key-123
go build -mod=readonly -o /tmp/noema ./cmd/noema
/tmp/noema -listen 127.0.0.1:18787
```

| 请求 | 结果 |
| --- | --- |
| `GET /healthz`（无 key） | 200 |
| `GET /v1/capabilities`（无 key） | 401 |
| `GET /v1/capabilities`（错 key） | 401 |
| `GET /v1/capabilities`（正确 key） | 200 + capability JSON |
| `GET /v1/ws`（WebSocket 升级，无 key） | 401 |
| `-listen` 且未设 `NOEMA_BIND_KEY` | 启动即报错退出，不监听 |
| `NOEMA_STATE_DIR` | 生成 `sessions/` |

**真实 provider，Node WebSocket**（2026-11-04，`127.0.0.1:8788`。握手 `Authorization: Bearer`，与文档同一把 bind key；key 不写在这里）：

1. `GET /healthz` → 200 `ok`
2. `GET /v1/capabilities`：无 key、错 key → 401；对 key → 200。`text_stream` / `cancel_turn` / `isolated_home_dir` = true，其余 false
3. chat「用一两句话介绍你自己。不要用工具。」→ `content` #1–#13 后 `done` #14。自称灯織，安静、偏核对证据。`run=run_<session>_1`
4. 同一 session `replay last_seq=0` → 正文一致，`replay_complete` 不占 `seq`
5. 新 session「从 1 慢慢数到 80」，出现 `content` 后立刻 cancel → 含 `cancelled` #5，`done_count=0`，正文停在 1–7。这是回合进行中的 Stop，终态不是事后补上的 `cancelled`

**Android 模拟器**（2026-11-04，#8 关闭。`Medium_Phone_API_37.0`，adb `emulator-5554`，debug 包 `app.noema.android.debug`。后端仍是上面的 `127.0.0.1:8788`。App 填 `ws://10.0.2.2:8788/v1/ws`，BIND_KEY 用文档里的开发值，不写在这里）：

1. 空 key 连默认 `8787`：界面 `401 Unauthorized`，session 未分配。
2. 改成 8788 后点连接：`connected`，session `1793775645690726002`。
3. 发 `count slowly from 1 to 40`，出现「停止」就点。界面「已取消」，正文停在 28。
4. 这条 session 的状态日志：`content` #1–#15，随后 `cancelled` #16，`done_count=0`。几秒后仍没有事后 `done`。
5. 飞行模式断开再点「连接」：同一 session，日志仍是 1 个 run、16 条事件，没有新回合。

**后续回归**：使用本机构造的 OpenAI 兼容端点，真实二进制跨进程重连同一 session，通过了序号延续、双主体账本与本地偏好联动。运行 `node scripts/verify-restart.cjs` 复现。真实模型跨重启、模型记忆与关系、写工具仍未验证。

`internal/transport` 的 `TestRestartReplayAndIdempotentReconnect` 用 stub engine 走真实 TCP + 真实落盘，覆盖发送、`seq` 落盘、重启续接、重放与幂等。那条测试的 `cancel` 发在 `done` 之后。进行中取消的证据是上面第 5 条。

问题定位：

- 401：App 里的 key 与后端不一致，或后端没设 `NOEMA_BIND_KEY`。
- 连接被拒：模拟器用 `10.0.2.2`，真机用电脑 LAN 地址；真机场景后端要 `-listen 0.0.0.0:8787`，此时 key 更不能省。
- 重放为空：检查 `NOEMA_STATE_DIR/sessions/*.jsonl` 是否有内容，以及重连时 `last_seq` 是否已经是最新。
- 重启后续 `seq`、幂等、断线重放：看 `TestRestartReplayAndIdempotentReconnect`（stub）。2026-11-04 的真模型只覆盖了同一次进程里的正文流、`replay last_seq=0` 和进行中 cancel。

## CI

`.github/workflows/ci.yml`：

- Go 1.25、`GOWORK=off`、`-mod=readonly`：`go mod verify`、`go vet`、`go test`、`go test -race`、`go build`。
- Android：`./gradlew :app:testDebugUnitTest`（JVM unit test，无真机、无 instrumentation）。
- 两个 job 都不打真实模型，不需要 provider 或 `NOEMA_API_KEY`。

## 验证

```bash
GOWORK=off go test -mod=readonly ./...
GOWORK=off go test -mod=readonly -race ./...
GOWORK=off go vet ./...
GOWORK=off go build -mod=readonly -o bin/noema ./cmd/noema

cd apps/android && ./gradlew :app:testDebugUnitTest
```

这些命令不调用真实模型。`-listen` 后的对话需要可用的 provider。