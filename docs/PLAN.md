# Polo Agent 实施方案（v2.1）

## 模块拆分
- `internal/protocol`：事件/命令 JSON 类型（单一事实源，`go generate` 出 `web/src/protocol.ts`）。
- `internal/workspace`：`.agent/` 目录契约（幂等创建）、路径沙箱、文件锁。
- `internal/store`：SQLite（modernc，纯 Go）11 张表；`internal/eventbus`：seq 单调 + 重放。
- `internal/llm`：openai / anthropic / fake 三个 provider + 带权信号量（对话轨优先）。
- `internal/tools`：注册表契约 + 内置工具（fs / shell / skill / mcp / control）；门禁与审批在引擎侧执行。
- `internal/skill`（SKILL.md 解析/索引/导入）、`internal/mcp`（stdio+HTTP 客户端、激活表、6 轮空闲释放）、
  `internal/watch`（fsnotify / schedule / mcp 通知，合并+限流）、`internal/approval`（不可逆清单）。
- `internal/agent`：内核（一份 Agent + AgentSpec 鸭子模式）、Run、循环、状态机、预算、压缩、子 Agent。
- `internal/lane`：对话轨 prompt / 规则路由 / 调度器（maxConcurrentRuns）。
- `internal/engine`：装配层（Session、Run 调度、写租约、卡片、审批、事件落库）。
- `cmd/polo`：`serve`（Wails 壳）/ `run`（headless NDJSON）/ `version`；`web/`：React 18 + Vite + Zustand 复古 UI。

## 实现顺序
M0 骨架（go.mod / Wails 壳 / 复古 token）→ M1 工作区+SQLite → M2 内核（fake provider + 单 Run 循环 + fs/shell）
→ M3 三条性格（self_check 门禁 / 反问 / 反驳 / 状态机）→ M4 Skill+MCP → M5 多轨并发（路由 / 安全点 / 租约 /
优先级 / watcher / 运行条）→ M6 子 Agent → M7 安全 / 偏好记忆 / eval-3r / 校验脚本 / README / exe。

## 最大风险
1. **并发正确性**：Run 各自 goroutine + 共享引擎状态，容易出现竞态 → 所有跨轨通信只走 eventbus 与 Run.Inbox，一律带锁、`go test -race`。
2. **阻塞式卡片的取消语义**：`awaiting_user` 期间既要能被 `interject` 唤醒回 `paused`，又不能误判为取消 → 用「epoch ctx + 待决原因标记」区分。
3. **工作量大**：28 条验收必须逐条落测试，靠 fake provider 做确定性断言，避免依赖真模型。
