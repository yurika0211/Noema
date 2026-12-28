# 双主体账本与开发者检查接口

Noema 的 `estuary/events.jsonl` 保存每个事件在每个主体下的最新版本。一个进程使用一个独立状态目录、一个角色（`hiori`）。只有持有该实例绑定凭据的开发者可以检查两个主体。每次请求都必须明确选择一个主体与作用域。接口不会把记录写入 SOUL、用户原文或模型上下文。

## 来源与权限

- `subject_id` 取 `user`、`character`。同一轮完成的对话共享 `event_id`，双方各有独立的 `revision`。会话 ID 和序号只用于追踪。
- `provenance.source_id` 和 `provenance.version` 指向同一主体的来源事件及其版本。原始事件指向自己。旧账本未标来源的正文可以检查，按系统推断处理。
- `claim=fact` 只证明该主体说过这句话。助手复述的承诺不能成为用户事实。事实投影复制同一主体的原话，`inference` 记录开发者提供的推断，不能进入事实召回。
- `real_interaction`、`fictional_scene`、`character_canon` 分开保存。旧的 `fictional=true` 映射为虚构场景。只有当前有效、具备来源的现实事实能召回。

## 开发者入口

服务端以 `Authorization: Bearer <绑定凭据>` 保护 `/v1/inspector/`。POST 请求须带 `Content-Type: application/json`，请求体上限 32 KiB。以下示例只使用合成内容，事件 ID 和版本从检查结果读取。

| 路径 | 操作 |
| --- | --- |
| GET `records?subject_id=user&namespace=event&status=all` | 返回 `records`，最近 100 条按写入顺序排列。有 `next_before_event_id` 时把它作为下一页的 `before_event_id`。 |
| POST `recall` | `{"subject_id":"user","namespace":"event","query":"路线"}`，按字面子串找最近 20 条，返回 `records`。查询词不进 URL。 |
| POST `search` | 请求结构同 `recall`，仅支持 `namespace=event`，返回 `hits`，最多 5 条。每条含 `subject_id`、`event_id`、`content` 和 `score`。 |
| POST `project` | `{"subject_id":"user","event_id":"evt_1","revision":1,"claim":"fact"}`，返回 `record`。推断改用 `"claim":"inference"` 并附 `text`。投影后在 `namespace=memory` 查看。 |
| POST `revise` | `{"subject_id":"user","namespace":"event","event_id":"evt_1","revision":1,"action":"correct","text":"我喜欢路线 A"}`，返回新 `record`。过期或删除将 action 改为 `expire` 或 `delete` 并移除 text。 |

`namespace` 可选值见[事件契约](estuary-event.schema.json)。无效请求返回 400，未找到返回 404，版本或状态冲突返回 409。发生冲突应重新读取最新版本。检查请求返回 `Cache-Control: no-store`。

## 主体索引

每个主体各有一份 `estuary/index/<subject>.sqlite`。需要启用 CGO 的 SQLite 驱动。挂接索引时按账本重建，在线修订先清旧投影。到了下一个生效或到期边界，首次索引查询会刷新投影。每条命中还要通过同主体、同事件、当前状态与正文一致性检查。只有现实事件原文进索引，记忆投影不会被重复索引。

对照查询可以给 `recall` 和 `search` 相同的事件请求。本地 hash 模式用空白分词后的字面命中比例排序，无法证明语义相关性。索引缺失或同步失败时不会返回未经核验的内容。发生存储错误时，先重新检查账本的版本，避免重复提交。

## 修订、过期和撤回

- 查询默认 `status=active`。有效期从 `valid_from` 开始，到 `valid_until` 为止，不含结束时刻。`expired` 仅列过期记录，`all` 同时包含 `pending`、`draft`、`superseded`、`deleted` 等非活动状态。非活动行只返回元数据，重启不会把旧稿升级为事实。
- 纠正使用当前 `revision`，可传 RFC 3339 格式的 `valid_until` 和同主体、同作用域、同来源类型的其他事件 ID 数组 `replace_ids`。纠正会替换原文，被取代的记录及旧投影进入 `superseded`。任一目标无效则整次修订失败。纠正派生事实须先纠正源事件，再重新投影。
- 显式过期清除该视角与其有效投影的正文。自然到期在读取时过滤；到期本身不会从权威文件抹去字节。
- **删除是对整个共同事件的隐私撤回。** 从源事件或派生记录发起都会清除双方视角和全部投影，避免助手回复复述私密内容。只保留最少的删除标记，递增 `consent_generation`，拒绝旧版本、重复 ID 和迟到的另一视角。
- 修订在账本锁内通过同目录临时文件、同步与替换提交，复杂度随记录数线性增长。异常结束后重启会校验来源和版本，完整行损坏或来源矛盾时拒绝加载，仍会截掉未换行的崩溃残尾。

要连同协议回放和本机引擎会话一起撤回，请单独使用[整会话撤回](session-erasure.md)。

这里的删除覆盖 Noema 记忆账本及其在线投影。独立的协议重放日志 `sessions/*.jsonl`、SDK 会话目录、备份和外部副本仍有自己的保留周期。这个接口不承诺全设备擦除，也不控制上游 SDK 的自动记忆注入。

## 可复现验证

在仓库根目录运行 `GOWORK=off go test -mod=readonly -race ./internal/estuary ./internal/transport`。合成回放覆盖双方不同路线偏好、无历史对照、纠正后旧版本回放、删除后重启、虚构和推断隔离、并发修订与 HTTP 请求拒绝。检查一万条合成记录的未命中成本可用 `GOWORK=off go test -run '^$' -bench BenchmarkRecallMiss -benchmem ./internal/estuary`。该基准排除磁盘与模型耗时。
