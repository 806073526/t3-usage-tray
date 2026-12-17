# T3 Code 会话用量助手 (`t3-usage-tray`)

Windows 桌面端系统托盘工具，只读解析本机 `~/.t3/userdata` 中的 `statev2.sqlite`、`usage-scan-cache-v18.json` 和 `usage-antigravity-cache-v1.json`，并补扫 Codex 的 `~/.codex/archived_sessions` 归档会话（含 `.jsonl.zst`），按 **主会话（含侧聊与子任务树）** 及 **模型维度** 展示总计、未缓存输入、缓存读取、输出（含推理）Token 用量。

## 数据目录设置（分享给同事即用）
程序默认按当前登录用户动态推导目录：

- T3 用户数据目录：`%USERPROFILE%\.t3\userdata`（若设置了 `CODEX_HOME` 则按其下 `sessions` / `archived_sessions` 定位 Codex 目录）
- Codex 归档会话目录：`%USERPROFILE%\.codex\archived_sessions`（或 `%CODEX_HOME%\archived_sessions`，也可用 `CODEX_ARCHIVED_DIR`）

如需指向其他位置，点击界面右上角 **⚙ 设置** 填写并“保存并刷新”；设置保存在 `%APPDATA%\T3UsageTray\settings.json`，留空即恢复默认值。命令行参数 `--data-dir` / `--config` 优先于界面设置，`--no-archive` 可只看 T3 扫描缓存原始口径。

## 目录结构
- `cmd/t3-usage-tray/`：单实例互斥、Win32 托盘 + WebView2 宿主、CLI `--dump-json` 自检模式
- `internal/usage/`：只读 SQLite 与缓存 JSON 聚合引擎及单测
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
