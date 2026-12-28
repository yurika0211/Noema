# 灯織本地角色包核对

[#33](https://github.com/yurika0211/Noema/issues/33) 仍在等正式资产和授权。此阶段只提供 Web 对话、剧场共用的清单核对入口。两个布局保留现有剪影和文本会话。没有集成 Cubism、没有口型或动画、没有 Android 渲染，也不提供文件下载。

## 使用

不配置时即可聊天。同源连接成功后展开「连接」，点「核对本地角色包」。页面只向本站的 `GET /v1/avatar/` 发送带 Bearer 的请求，不跟随重定向。切换布局不重复发请求。修改密钥或地址后须重新连接。

- `unavailable` 表示未配置，页面显示「Live2D 待资产，当前使用剪影。」
- `verified` 表示服务启动时校验通过。结果只含角色 ID、版本、署名、再分发声明和两组允许的 ID。点击读取启动快照。替换文件后须重启重验。

在单独的本地目录解包。由维护者核对书面授权、署名和发行范围，再从可信交付渠道独立取得 `manifest.json` 原始字节的 SHA-256。把绝对目录设为 `NOEMA_AVATAR_DIR`，把 64 位小写十六进制摘要设为 `NOEMA_AVATAR_SHA256`。两项必须同时设置或同时省略。半配置、哈希错误或清单不合规会拒绝载入。不要从待检目录自动生成受信任的固定值。不要把私有资产、SDK 或密钥提交到公开仓库。

## 本地核对规则

沿用 [#36 的交付约定](https://github.com/yurika0211/Noema/pull/36)，补充机器可读的署名与许可声明。

| 字段 | 约束 |
| --- | --- |
| `schema_version`、`id`、`display_name` | 依次为 `noema.character-assets.v1`、`hiori`、`灯織` |
| `version` | 三段十进制，例如 `0.1.0`，每段最多六位，无多余前导零 |
| `license`、`attribution` | `LICENSE.txt` 或 `见 LICENSE.txt`，另附不超过 128 字符的纯文本署名。许可证须为非空 UTF-8 文件 |
| `local_use_allowed`、`redistribution_allowed` | 前者必须为 `true`，后者须明确为布尔值。即使允许再分发也不会发布 |
| `live2d.model`、`live2d.runtime` | `live2d/hiori.model3.json`，运行时声明 `cubism4` 或 `cubism5` |
| `stills.bust`、`stills.theater` | `still/hiori-bust.png` 和 `still/hiori-theater.png`，也接受 WebP |
| `backgrounds.library` | 可选的 `bg/library.jpg` 或 `bg/library.webp` |
| `expression_ids` | `neutral`、`thinking`、`focused`、`smile`、`shy`、`puzzled`，各一次 |
| `motion_ids` | `idle_breath` 和 `idle_blink`，各一次 |
| `files` | 每项含包根目录相对路径 `path` 和小写 `sha256`。恰好列出许可证、两张回退图、可选背景、模型描述符和其全部引用。最多 64 项。清单本身由环境变量单独固定 |

模型描述符须为 `Version: 3`。`FileReferences` 的路径相对 `live2d/`，只接受以下资源。

- `Moc` 为 `hiori.moc3`，`Textures` 至少一张 `textures/<名称>.png` 或 WebP。名称用 ASCII 字母、数字、下划线或短横线，最多 80 字符。
- `Physics` 和 `DisplayInfo` 分别可引用 `hiori.physics3.json` 和 `hiori.cdi3.json`。
- `Expressions` 的 `Name` 对应 `expressions/<id>.exp3.json`。`Motions` 的 `Idle` 组或同名组引用 `motions/<id>.motion3.json`。若眨眼由非空 `EyeBlink` 参数组提供，可省略眨眼动作文件。

只读普通文件，拒绝包内符号链接、重复引用、额外清单条目、未知字段、脚本和网络资源路径。没有引用的旁文件不会被读取或发布。清单和许可证各限 64 KiB，模型描述符限 256 KiB。其他文件每个限 64 MiB，含许可证总计限 256 MiB。

## 验证边界

`go test -race ./internal/avatar ./apps/web` 使用临时合成字节和模拟连接，覆盖篡改、路径、重定向策略、两种布局和过期响应。核对只验证声明与字节完整性，无法证明许可有效、文件格式可渲染或外观达标。正式接入仍需人工检查许可、官方 Viewer 和 Web、Android 实机验证。
