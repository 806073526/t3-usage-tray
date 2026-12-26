# AI 会话用量助手 (`t3-usage-tray`)

Windows 桌面端系统托盘工具，纯只读聚合本机多源 AI 会话与 Token 用量，按 **主会话（含侧聊与子任务树）**、**来源** 及 **模型维度** 展示总计、未缓存输入、缓存读取、输出（含推理）Token 用量，并支持会后正文/工具调用预览与一键跳转到对应客户端。

## 多源数据口径（纯只读）
程序默认按当前登录用户动态推导以下目录与文件（绝不写入外部客户端状态库）：

- **T3 Code 数据目录**：`%USERPROFILE%\.t3\userdata`（读取 `statev2.sqlite`、`usage-scan-cache-v22.json` / `.changes`、`usage-scan-cache-v18.json`、`usage-antigravity-cache-v1.json`）
- **Codex 会话与归档目录**：`%USERPROFILE%\.codex\sessions` 与 `%USERPROFILE%\.codex\archived_sessions`（含 `.jsonl.zst`；若设置了 `CODEX_HOME` / `CODEX_SESSIONS_DIR` / `CODEX_ARCHIVED_DIR` 则优先使用）
- **Antigravity 原生日志与会话库**：增量扫描 `%APPDATA%\orca\agy-sessions`、`%USERPROFILE%\.t3\userdata\providers\antigravity`、`%USERPROFILE%\.gemini\antigravity*` 下的 `acp-server-*.log` 与 `conversations/*.db`，并与 T3 缓存按请求 key 严格去重
- **Orca 桌面端元数据**：只读读取 `%APPDATA%\orca` 下 `profile-state.db`、`agent-session-domain.db`、`orchestration.db`（`?mode=ro`），自动识别 Bot 名称、任务标题、父子 Worker 树及项目归属（Evol 角色 Bot 归入 `E:\evolWork`，`华仔个人助手` 归入 `E:\selfWork`）
- **Gemini 网页端 MCP 工具估算**：只读读取 `%APPDATA%\T3UsageTray\gemini-web-mcp-usage.jsonl`（由 `local-dev-mcp` 非阻塞只追加写入），聚合为「网页工具·估算」会话，可通过工具栏「含网页端工具估算」开关控制

## 核心功能
- **来源与多维筛选**：支持按项目、来源（T3 Code / Orca / Codex / Gemini 网页工具 / 其他本地）、模型、时间窗口（过去 24 小时 / 今天 / 昨天 / 近 7 天 / 近 30 天 / 全部 / 自定义）筛选及按小时/天趋势柱状图展示
- **完整父会话搜索口径**：默认开启「完整会话口径」，搜索任务号或关键词命中主会话或任意子任务/侧聊时保留整棵父会话树并展示全链路累计消耗，同时在局部时间窗口下对比显示当前窗口消耗
- **会话预览与跳转**：支持在列表内只读预览对话消息/工具调用摘要，并一键跳转打开对应的 T3 Code 会话、Orca 会话或 Gemini 网页对话
- **窗口与设置**：支持全屏/缩放/跨屏 DPI 自适应重绘与托盘置顶切换；点击右上角 **⚙ 设置** 可自定义目录与 JSONL 路径，配置保存在 `%APPDATA%\T3UsageTray\settings.json`，命令行 `--data-dir` / `--config` 优先于界面设置，`--no-archive` 可忽略 Codex 归档

## 目录结构
- `cmd/t3-usage-tray/`：单实例互斥、Win32 托盘 + WebView2 宿主、CLI `--dump-json` 自检模式
- `internal/usage/`：多源只读聚合引擎、Antigravity 原生扫描、Orca 只读归属、Gemini 网页 MCP 读取、会话预览/跳转与单测
- `internal/tray/` & `internal/trayicon/`：Win32 系统托盘与内置图标
- `internal/autostart/`：Windows 当前用户开机自启注册表管理
- `ui/`：`embed` 内嵌单页看板

## 编译与运行
```powershell
.\build.ps1
# 运行托盘程序
.\dist\t3-usage-tray.exe
# 启动时直接隐藏到托盘
.\dist\t3-usage-tray.exe --hidden
# 只读命令行导出聚合 JSON（用于核对数据）
.\dist\t3-usage-tray.exe --dump-json 24h
# 自定义时间范围（含起始、截止，截止留空表示至今）
.\dist\t3-usage-tray.exe --dump-json custom --since "2026-12-14 00:00" --until "2026-12-15 13:00"
# 仅使用 T3 扫描缓存，不补扫 Codex 归档
.\dist\t3-usage-tray.exe --dump-json all --no-archive
```
