# T3 Code 用量与线程关联 —— 只读 Schema 探测报告

- 探测时间：2026-12-15
- 探测方式：全部只读（SQLite `mode=ro`，JSON 文件仅读取）
- 未修改 `.t3` 下任何文件

---

## 1. `statev2.sqlite` 表清单与建表 SQL

文件：`C:\Users\Administrator\.t3\userdata\statev2.sqlite`

`sqlite_master` 中 `type='table'` 共 **72** 张表，无视图。完整清单：

```
agent_feedback                                         orchestration_v2_projection_thread_item_counts
auth_connect_devices                                   orchestration_v2_projection_threads
auth_pairing_links                                     orchestration_v2_projection_turn_item_counts
auth_sessions                                          orchestration_v2_projection_turn_items
effect_sql_migrations                                  orchestration_v2_thread_launch_workflows
issue_tracker_accounts                                 orchestration_v2_turn_item_positions
issue_tracker_bindings                                 peer_environment_links
layout_command_approvals                               pending_settle_scripts
mcp_app_model_context                                  projection_projects
orchestration_command_receipts                         projection_thread_messages
orchestration_events                                   projection_thread_pull_requests
orchestration_v2_command_receipts                      projection_thread_sessions
orchestration_v2_effect_outbox                         projection_threads
orchestration_v2_events                                provider_session_runtime
orchestration_v2_legacy_imports                        pull_request_files_viewed
orchestration_v2_message_search                        pull_request_review_guides
orchestration_v2_message_search_config                 scheduled_task_webhook_deliveries
orchestration_v2_message_search_data                   scheduled_task_webhook_pending
orchestration_v2_message_search_docsize                scheduled_task_webhook_relay_deliveries
orchestration_v2_message_search_idx                    scheduled_task_webhook_replay_keys
orchestration_v2_projection_checkpoint_scopes          scheduled_tasks
orchestration_v2_projection_checkpoints                sqlite_sequence
orchestration_v2_projection_context_handoffs           task_folders
orchestration_v2_projection_context_transfers          workflow_hooks
orchestration_v2_projection_messages                   workflow_mail
orchestration_v2_projection_metadata                   workflow_marks
orchestration_v2_projection_nodes                      workflow_opened_run_receipts
orchestration_v2_projection_plans                      workflow_pool_places
orchestration_v2_projection_provider_session_bindings  workflow_run_references
orchestration_v2_projection_provider_sessions          workflow_run_result_previews
orchestration_v2_projection_provider_threads           workflow_runs
orchestration_v2_projection_provider_turns             workflow_signals
orchestration_v2_projection_run_attempts               workflow_steps
orchestration_v2_projection_runs                       workflow_store
orchestration_v2_projection_runtime_requests           workflow_triggers
orchestration_v2_projection_subagents                  workflow_waits
```

### 与本次探测相关的建表 SQL（原文）

```sql
CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  title TEXT NOT NULL,
  default_provider TEXT NOT NULL,
  runtime_mode TEXT NOT NULL,
  interaction_mode TEXT NOT NULL,
  active_provider_thread_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  archived_at TEXT,
  deleted_at TEXT,
  payload_json TEXT NOT NULL,
  provider_instance_id TEXT,
  fork_run_ids_json TEXT
)

CREATE TABLE orchestration_v2_projection_subagents (
  subagent_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  run_id TEXT,
  parent_node_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  provider_thread_id TEXT,
  child_thread_id TEXT,
  origin TEXT NOT NULL,
  status TEXT NOT NULL,
  started_at TEXT,
  completed_at TEXT,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  driver TEXT,
  provider_instance_id TEXT,
  completion_delivery_state TEXT
)

CREATE TABLE orchestration_v2_projection_provider_threads (
  provider_thread_id TEXT PRIMARY KEY,
  thread_id TEXT,
  owner_node_id TEXT,
  provider TEXT NOT NULL,
  provider_session_id TEXT,
  status TEXT NOT NULL,
  first_run_ordinal INTEGER,
  last_run_ordinal INTEGER,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  driver TEXT,
  provider_instance_id TEXT
)

CREATE TABLE orchestration_v2_projection_provider_sessions (
  provider_session_id TEXT PRIMARY KEY,
  thread_id TEXT,
  provider TEXT NOT NULL,
  status TEXT NOT NULL,
  model TEXT,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  driver TEXT,
  provider_instance_id TEXT
)

CREATE TABLE orchestration_v2_projection_nodes (
  node_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  run_id TEXT,
  parent_node_id TEXT,
  root_node_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  status TEXT NOT NULL,
  provider_thread_id TEXT,
  provider_turn_id TEXT,
  runtime_request_id TEXT,
  checkpoint_scope_id TEXT,
  started_at TEXT,
  completed_at TEXT,
  payload_json TEXT NOT NULL
)

CREATE TABLE projection_projects (
  project_id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  workspace_root TEXT NOT NULL,
  scripts_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  deleted_at TEXT,
  default_model_selection_json TEXT,
  default_thread_env_mode TEXT,
  favicon_path TEXT,
  auto_pull INTEGER NOT NULL DEFAULT 0,
  project_icon_json TEXT,
  pinned_at TEXT,
  archived_at TEXT,
  has_custom_title INTEGER NOT NULL DEFAULT 0,
  tracked_folders_json TEXT NOT NULL DEFAULT '[]'
)

CREATE TABLE projection_thread_sessions (
  thread_id TEXT PRIMARY KEY,
  status TEXT NOT NULL,
  provider_name TEXT,
  provider_session_id TEXT,
  provider_thread_id TEXT,
  active_turn_id TEXT,
  last_error TEXT,
  updated_at TEXT NOT NULL,
  runtime_mode TEXT NOT NULL DEFAULT 'full-access',
  provider_instance_id TEXT
)
```

### 主线程 / 子任务线程的关联落点

**结论：父子关系在 `orchestration_v2_projection_subagents`，一行代表一次 `delegate_task` 派发。**

| 语义 | 表 | 字段 |
|---|---|---|
| 父（主）线程 ID | `orchestration_v2_projection_subagents` | `thread_id`（父线程） |
| 子线程 ID | `orchestration_v2_projection_subagents` | `child_thread_id` |
| 子线程所属节点 | 同上 | `parent_node_id` → `orchestration_v2_projection_nodes.node_id` |
| 子线程在哪条 run 下 | 同上 | `run_id` |
| 子线程的 provider | 同上 | `provider` / `driver` / `provider_instance_id` |
| 子线程的 provider 线程 | 同上 | `provider_thread_id` → `orchestration_v2_projection_provider_threads.provider_thread_id` |
| 子线程的底层会话 ID | `orchestration_v2_projection_provider_threads` | `payload_json.nativeThreadRef.nativeId`（即 Antigravity `conversationId` / Codex rollout session id） |
| 子线程标题 | `orchestration_v2_projection_threads` | `title`（按 `child_thread_id = thread_id` join） |
| 项目路径 | `projection_projects` | `workspace_root`（按 `thread_id → project_id` join） |

**重要补充**：子线程本身也是 `orchestration_v2_projection_threads` 里的一行，因此 `child_thread_id` 可以直接当 `thread_id` 去做二次关联（标题、项目、provider thread 都能查到）。表里没有单独的 `parent_thread_id` 列，父关系只能从 subagents 表反查，或从 `payload_json` 里读 `threadId` / `parentNodeId`。

### 真实关联样例（已脱敏：标题只保留业务关键词，路径保留根目录）

样例 1 —— Antigravity 子任务：

```
父线程 thread_id      : d1b31ddd-b9dc-4ca3-bb41-65aa9396693d
子线程 child_thread_id : thread:delegated-task:command%3Amcp%3A643f27bb-2760-4fb5-966b-12a9b5f8b654%3Adelegate-task%3A91ef7a67-2a5d-4a07-837d-e1855f894c9c
provider              : antigravity
子线程标题             : “快速检查复测”（原样保留中文标题，仅截断）
项目路径               : E:\evolWork\_worktrees
provider_session_id   : provider-session:provider-instance:antigravity:thread:thread%3Adelegated-task%3A...:a191ff97-f98d-409d-ae8b-7dcf6e07bff3
nativeThreadRef       : {"driver":"antigravity","nativeId":"04dfccf2-0b79-4956-80f0-72a3fd0bdd0f","strength":"strong"}
origin / status       : app_owned / completed
```

样例 2 —— Codex（magpie-codex）子任务：

```
父线程 thread_id      : d1b31ddd-b9dc-4ca3-bb41-65aa9396693d
子线程 child_thread_id : thread:delegated-task:command%3Amcp%3Ab6876a37-a17d-415c-8730-c2d603a578e7%3Adelegate-task%3A60dfa83b-2642-41bb-acd5-4a796266b971
provider              : magpie-codex（driver=codex）
子线程标题             : （payload 中 title 字段，已截断）
项目路径               : E:\evolWork\_worktrees
provider_thread_id    : provider-thread:provider:codex:native-thread:pending%3Arun%3Athread%3A...%3Aordinal%3A1
nativeThreadRef       : provider_threads.payload_json.nativeThreadRef.nativeId = 01a2...（Codex rollout session id）
origin / status       : app_owned / completed
```

**可复现 SQL**（只读）：

```sql
SELECT s.child_thread_id,
       s.thread_id            AS parent_thread_id,
       s.provider,
       s.provider_thread_id,
       t.title,
       p.workspace_root,
       pt.provider_session_id,
       json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') AS native_conversation_id
FROM orchestration_v2_projection_subagents s
JOIN orchestration_v2_projection_threads t
  ON t.thread_id = s.child_thread_id
JOIN projection_projects p
  ON p.project_id = t.project_id
LEFT JOIN orchestration_v2_projection_provider_threads pt
  ON pt.provider_thread_id = s.provider_thread_id
WHERE s.child_thread_id IS NOT NULL
ORDER BY s.started_at DESC;
```

---

## 2. `usage-scan-cache-v18.json` 结构与字段含义

文件：`C:\Users\Administrator\.t3\userdata\usage-scan-cache-v18.json`

### 顶层结构

```json
{
  "version": 18,
  "files":   { "<绝对文件路径>": { ...单文件扫描结果... } },
  "sources": { "<provider>\u0000<目录>": { "dir": "...", "volumeId": "..." } },
  "coveredSince": { "<provider>\u0000<目录>": 1789109077173 },
  "models":  ["gpt-5.5", "deepseek-v4.1-flash", ...],
  "sessions": ["019e9c33-...", "019f421c-...", ...]
}
```

- `files`：**主数据**，键是会话文件的绝对路径（Codex 是 `rollout-*.jsonl[.zst]`，Claude 是 `*.jsonl`）。当前样本 1000 条。
- `sources`：扫描来源目录及卷标识，键里用 `\u0000` 分隔 provider 与目录。
- `coveredSince`：增量扫描起点（毫秒时间戳）。
- `models`：出现过的模型名，仅作索引。
- `sessions`：出现过的会话 ID，仅作索引。

### 单文件记录（`files[*]`）字段

| 键 | 类型 | 含义 |
|---|---|---|
| `s` | int | 文件大小（字节） |
| `m` | float | 文件修改时间（毫秒，含小数） |
| `p` | string | provider：`codex` / `claude` / `grok` / `pi` |
| `o` | int | 已扫描到的字节偏移（offset） |
| `gl` / `gh` | int | 该文件覆盖的时间范围下界 / 上界（毫秒） |
| `t` | array | 工具调用统计（样本中多为空 `[]`） |
| `mr` | int | malformed record 数 |
| `cs` | object\|null | 会话状态（sessionId、累计用量、模型、turnId 等） |
| `fi` | string | 仅 162 条记录出现，文件标识（`fi` = file id） |
| `r` | array | **逐请求记录数组**，每行 12 列 |

`cs`（会话状态）关键子字段：

```json
{
  "model": "gpt-5.5",
  "speed": "standard",
  "sessionId": "019e9c33-d905-7511-b452-7a21e6df2b29",
  "lastUsageSignature": "{\"input_tokens\":193488,\"cached_input_tokens\":179584,\"cache_write_input_tokens\":0,\"output_tokens\":884,\"reasoning_output_tokens\":516,\"total_tokens\":194372}",
  "lastCumulativeUsage": {
    "input_tokens": 2999791,
    "cached_input_tokens": 2785792,
    "cache_write_input_tokens": 0,
    "output_tokens": 20767,
    "reasoning_output_tokens": 11761,
    "total_tokens": 3020558
  },
  "latestCumulativeAtMs": 1780738256954,
  "requestLedgerActive": false,
  "malformedRecords": 0,
  "sawSessionMeta": true,
  "modelProvider": "magpie",
  "turnId": "019e9c42-c13a-73b0-ab8c-cf27529113c4"
}
```

### `r` 单行 12 列的下标含义

真实样本：

```json
[1780737175660, 0, 0, 25224, 1920, 0, 430, 244, null, null, 0, null]
[1780737192638, 0, 0, 2074, 26496, 0, 563, 307, null, null, 0, null]
```

| 下标 | 含义 | 证据 |
|---|---|---|
| `r[0]` | 请求时间戳（毫秒） | 与 `lastCumulativeAtMs` 同量级 |
| `r[1]` | 保留位（样本恒为 0） | 全部样本为 0 |
| `r[2]` | 保留位（样本恒为 0） | 全部样本为 0 |
| `r[3]` | **uncached input tokens** | 求和 = cumulative `input_tokens - cached_input_tokens` |
| `r[4]` | **cached_input tokens** | 求和 = cumulative `cached_input_tokens`（2,785,792 完全相等） |
| `r[5]` | cache_write tokens | 求和 = 0，与 `cache_write_input_tokens: 0` 一致 |
| `r[6]` | **output tokens** | 求和 = cumulative `output_tokens`（20,767 完全相等） |
| `r[7]` | **reasoning tokens** | 求和 = cumulative `reasoning_output_tokens`（11,761 完全相等） |
| `r[8]` | 保留位（样本恒为 `null`） | 全部样本为 null |
| `r[9]` | 保留位（样本恒为 `null`） | 全部样本为 null |
| `r[10]` | 保留位（样本恒为 0） | 全部样本为 0 |
| `r[11]` | 保留位（样本恒为 `null`） | 全部样本为 null |

**没有单独的“模型名”列**：模型名在 `cs.model`（单文件级别），同一文件内多模型的情况需要看 `cs` 或该文件的 session 边界；`files` 的键（路径）里带有 provider 与会话 ID，可作为会话标识。

### `input` 是否包含 `cached_input` —— 已核实

**是。Codex 的 `input_tokens` 是“含缓存的输入总量”，`cached_input_tokens` 是其中被缓存命中的部分。**

证据（同一文件）：

```
lastCumulativeUsage.input_tokens              = 2,999,791
lastCumulativeUsage.cached_input_tokens       = 2,785,792
lastUsageSignature.input_tokens               =   193,488
lastUsageSignature.cached_input_tokens        =   179,584

Σ r[3] (uncached)  = 213,999        →  2,999,791 - 2,785,792 = 213,999  ✅
Σ r[4] (cached)    = 2,785,792      →  完全相等                        ✅
```

因此：
- **计费/展示的“输入总量”应取 `input_tokens`（含缓存）**；
- 若要算“真实未缓存输入”，用 `input_tokens - cached_input_tokens`（即 `r[3]` 求和）；
- 不要用 `r[3] + r[4]` 当作 `input_tokens` 的替代，二者是“部分 + 部分 = 总量”的关系。

补充：全量 981 个带 `cs.lastCumulativeUsage` 且 `r` 非空的文件中，892 个严格满足上述关系；89 个不满足（81 个 `.zst`、8 个 `.jsonl`），集中在较老或压缩过的会话，属于“增量扫描未从文件头开始 / 累计值来自不同起点”的偏差，不影响“`input` 含 `cached`”这一语义结论。

---

## 3. `usage-antigravity-cache-v1.json` 与 `usage-summary-cache-v1.json`

### 3.1 `usage-antigravity-cache-v1.json`

文件：`C:\Users\Administrator\.t3\userdata\usage-antigravity-cache-v1.json`

顶层：

```json
{
  "version": 1,
  "strings": ["gemini-3.8-flash-n", "claude-sonnet-5-5-low", "03ecafc0-...", "", ...],
  "databases": {
    "<会话 .db 绝对路径>": {
      "f": "12681216:1797301756628.3433:.../0:1797302017066.11:...",
      "m": [[1525, 9]],
      "c": [ [1796654270263, 9, 121, 19117, 0, 0, 710, 518, "antigravity:11:...", 1525, 4, 2, [...]], ... ]
    }
  }
}
```

- `strings`：**字符串池**，所有模型名、会话 ID、空串等重复字符串存这里，数组下标就是引用值。当前 147 项。
- `databases`：键是 Antigravity 会话库路径，值是该库的扫描结果。
- `f`：文件指纹（大小:起始时间:结束时间/...），用于判断是否需要重扫。
- `m`：**模型槽位映射**，`[[providerModelId, stringsIndex], ...]`。例：`[[1525, 9]]` 表示槽位 1525 → `strings[9] = "gemini-4-hydrogen"`。
- `c`：**逐请求记录**，每行 13 列。

`c` 单行 13 列的下标含义（真实样本 `5213bc61-...db`）：

| 下标 | 含义 | 样例值 |
|---|---|---|
| `c[0]` | 请求时间戳（毫秒） | `1796654270263` |
| `c[1]` | 保留位（样本恒为 9） | `9` |
| `c[2]` | 保留位（样本恒为 121） | `121` |
| `c[3]` | **input tokens（未缓存）** | `19117` |
| `c[4]` | **cached input tokens** | `0` / `19118` |
| `c[5]` | cache_write tokens | `0` |
| `c[6]` | **output tokens** | `710` |
| `c[7]` | **reasoning tokens** | `518` |
| `c[8]` | 请求 ID（`antigravity:<len>:<id>`） | `antigravity:11:uMQWa7f_...` |
| `c[9]` | **模型槽位 ID**（不是模型名，也不是 `strings` 下标） | `1525` |
| `c[10]` | 保留位（样本为 `4` 或 `0`） | `4` |
| `c[11]` | 保留位（样本为 `1` 或 `2`） | `2` |
| `c[12]` | 同一请求的等价 ID 列表 | `["antigravity:11:...", "antigravity:12:...", "antigravity:7:..."]` |

**模型名在哪**：模型名不在 `c` 行里。取法：

```
modelSlotId = c[9]
stringsIndex = m 中 providerModelId == modelSlotId 的那一项的第二个元素
modelName    = strings[stringsIndex]
```

实测：`c[9] = 1525` → `m = [[1525, 9]]` → `strings[9] = "gemini-4-hydrogen"`。

样例（同一会话两条真实记录，已脱敏无关字段）：

```json
[1796654270263, 9, 121, 19117, 0, 0, 710, 518, "antigravity:11:uMQWa7f_JevajdoP6JCg8Qw", 1525, 4, 2, ["antigravity:11:...", "antigravity:12:...", "antigravity:7:..."]]
[1796654276163, 9, 121, 15993, 19118, 0, 502, 110, "antigravity:11:v8QWa8iPJsCcm9cP_crhuAs", 1525, 4, 2, [...]]
```

注意：这里的 `c[3]` 是**不含缓存的输入**，与 Codex 的 `r[3]` 语义一致；`c[4]` 是缓存命中量，二者相加才是总输入。

### 3.2 `usage-summary-cache-v1.json`

文件：`C:\Users\Administrator\.t3\userdata\usage-summary-cache-v1.json`

顶层：

```json
{
  "version": 1,
  "contractVersion": 6,
  "scanCacheSize": 31089008,
  "scanCacheMtimeMs": 1797299863172,
  "ratesCacheSize": 4269214,
  "ratesCacheMtimeMs": 1797240911692,
  "entries": [
    {
      "key": "[\"Asia/Shanghai\",\"2026-12-09\",\"2026-12-15\",\"day\",null,{...provider 配置...}]",
      "summary": {
        "contractVersion": 6,
        "readAt": "2026-12-15T01:57:41.106Z",
        "timeZone": "Asia/Shanghai",
        "sinceDay": "2026-12-09",
        "untilDay": "2026-12-15",
        "buckets": [ ... ],
        "sources": [ ... ],
        "pricing": { ... },
        "scanDurationMs": ...,
        "accessRequests": []
      }
    }
  ]
}
```

- `entries`：按“查询条件（时区 + 起止日 + 粒度 + 价格覆盖/别名/provider 实例）”缓存的汇总结果，键是序列化后的条件字符串。
- `summary.buckets`：**按天 × provider × model × 来源目录**聚合的桶，每个桶一条。
- 桶字段：`day`、`provider`、`model`（模型名就在这一层，不在数组下标里）、`sourcePath`、`totals{uncachedInputTokens, cachedInputTokens, cacheCreationTokens, outputTokens, reasoningTokens}`、`costUsd`、`cacheSavingsUsd`、`categoryCostUsd{input,cacheRead,cacheWrite,output}`、`costSource`、`records`、`unpricedRecords`、`unpricedTokens`、`sessions`。
- `summary.sources`：扫描来源指纹（hostId、provider、resolvedHomePath、volumeId、physicalSourceId）及扫描统计（scannedFiles、distinctSessions、malformedRecords）。

样例桶（真实数据，路径已压缩为示意）：

```json
{
  "day": "2026-12-09",
  "provider": "antigravity",
  "model": "gemini-4-hydrogen",
  "sourcePath": "C:\\Users\\Administrator\\.t3\\userdata\\providers\\antigravity\\<hash>\\antigravity-acp\\conversations",
  "totals": {
    "uncachedInputTokens": 12721800,
    "cachedInputTokens": 190000159,
    "cacheCreationTokens": 0,
    "outputTokens": 864043,
    "reasoningTokens": 378044
  },
  "costUsd": 39.813034424999984,
  "cacheSavingsUsd": 270.7502265749997,
  "categoryCostUsd": {"input": 19.0827, "cacheRead": 14.250012, "cacheWrite": 0, "output": 6.480322},
  "costSource": "modelPriced",
  "records": 888,
  "unpricedRecords": 0,
  "unpricedTokens": 0,
  "sessions": 4
}
```

**字段语义对照**：`usage-antigravity-cache-v1.json` 是“逐请求原始记录”，`usage-summary-cache-v1.json` 是“按天/模型/来源聚合后的结果”。前者适合精确到单会话，后者适合看趋势；两者模型名一个要经 `m → strings` 解析，一个直接就是 `model` 字段。

---

## 4. 从 `statev2.sqlite` 线程记录关联到两个 usage 缓存

### 4.1 关联键总览

```
statev2.sqlite
  orchestration_v2_projection_threads.thread_id
        │
        ├─ orchestration_v2_projection_subagents.thread_id / child_thread_id   （父子关系）
        │
        └─ orchestration_v2_projection_provider_threads.thread_id
                 └─ payload_json.nativeThreadRef.nativeId
                          │
                          ├─ Antigravity：= <conversationId>
                          │     → usage-antigravity-cache-v1.json
                          │         databases["...\antigravity-acp\conversations\<conversationId>.db"]
                          │     → usage-summary-cache-v1.json
                          │         buckets[].sourcePath = "...\antigravity-acp\conversations"
                          │         （桶内不再区分单会话，只到 provider+model+来源）
                          │
                          └─ Codex：= rollout session id（如 019e9c33-...）
                                → usage-scan-cache-v18.json
                                    files["...\sessions\...\rollout-*-<sessionId>.jsonl[.zst]"]
                                    files[...].cs.sessionId = <sessionId>
```

### 4.2 具体关联方式

**A. 线程 → Antigravity 逐请求缓存（可精确到单会话）**

```sql
-- 取线程的 conversationId
SELECT thread_id,
       json_extract(payload_json, '$.nativeThreadRef.nativeId') AS conversation_id
FROM orchestration_v2_projection_provider_threads
WHERE provider = 'antigravity';
```

拿到 `conversation_id` 后，在 JSON 里按路径后缀匹配：

```
databases 的键 = "...\antigravity-acp\conversations\<conversation_id>.db"
```

实测：**57 条 Antigravity provider_thread 记录，57 条的 `nativeId` 全部能在 `conversations\` 目录找到对应 `.db`，0 条落空。**

**B. 线程 → Codex 逐请求缓存（可精确到单会话）**

```sql
SELECT thread_id,
       json_extract(payload_json, '$.nativeThreadRef.nativeId') AS session_id
FROM orchestration_v2_projection_provider_threads
WHERE provider IN ('codex','magpie-codex');
```

`nativeId` 即 Codex rollout 的 session id；在 `usage-scan-cache-v18.json` 里：
- 路径匹配：`files` 的键以 `rollout-<时间>-<session_id>.jsonl[.zst]` 结尾；
- 内容匹配：`files[...].cs.sessionId == session_id`（更稳，避免路径被改名）。

**C. 线程 → 汇总桶（只能到“天 + 模型 + 来源”，不能到单会话）**

`usage-summary-cache-v1.json` 的 `buckets` 只有 `sourcePath`（目录级），没有 `conversationId`/`sessionId`。因此：
- 能回答“这个目录/模型/某天一共用了多少”；
- **不能**只靠 summary 缓存回答“某一个会话用了多少”，需要回到 A/B 的逐请求缓存。

### 4.3 父子线程一起算用量时的链路

```
主线程 thread_id
  ├─ 自身：provider_threads(thread_id=主线程) → nativeId → 缓存
  └─ 子线程：subagents(thread_id=主线程).child_thread_id
               ├─ 标题/项目：orchestration_v2_projection_threads(child_thread_id)
               └─ 用量：provider_threads(thread_id=child_thread_id) → nativeId → 缓存
```

即：**按主线程汇总用量 = 主线程自身 nativeId 的记录 + 所有 `subagents.thread_id = 主线程` 的 `child_thread_id` 各自 nativeId 的记录。** 子线程本身也是独立 thread，不能只按主线程一个 ID 去缓存里查。

---

## 5. 结论摘要

1. 父子线程关联的**唯一权威表**是 `orchestration_v2_projection_subagents`：`thread_id`（父）+ `child_thread_id`（子），配合 `provider_thread_id` 拿底层会话。
2. 底层会话 ID 统一在 `orchestration_v2_projection_provider_threads.payload_json.nativeThreadRef.nativeId`；Antigravity 是 conversationId，Codex 是 rollout session id。
3. `usage-scan-cache-v18.json` 的 `r` 是 12 列紧凑数组，`r[3]=uncached input`、`r[4]=cached`、`r[6]=output`、`r[7]=reasoning`；**Codex 的 `input_tokens` 含 `cached_input_tokens`**。
4. `usage-antigravity-cache-v1.json` 的 `c` 是 13 列紧凑数组，模型名要经 `c[9] → m → strings` 两级解析。
5. 精确到单会话的用量只能从 `usage-scan-cache-v18.json`（Codex）或 `usage-antigravity-cache-v1.json`（Antigravity）取；`usage-summary-cache-v1.json` 只到“天 + provider + 模型 + 目录”。
