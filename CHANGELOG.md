# Changelog

所有版本变更按时间倒序记录。格式参照 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.0.0/)，版本号遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

---

## [0.3.5] - 2026-10-16

### 新增

- **指标端点**：`GET /api/v1/metrics` 以 Prometheus 文本格式暴露运行时指标（session / tool / MCP 子系统各自的计数/状态指标），路由总数更新为 40。
- **SSE Last-Event-ID 断线重放**：Hub 新增 512 槽环形帧缓冲，客户端重连时携带 `Last-Event-ID` 头可从断点续传，无需重新加载历史消息。
- **session_event SSE 帧**：Session 暂停/恢复时通过 SSE 向所有订阅者推送 `session_event` 状态变更帧（`type: "state_changed"`）。
- **Plugin JSON Schema 完整校验**：`validateConfigSchema` 从仅检查 `required` 字段升级为完整 JSON Schema 子集校验器，支持 `type`、`properties`、`enum`、`minimum/maximum`、`minLength/maxLength`、`pattern`、`items`、`minItems/maxItems` 等关键字，递归验证嵌套属性。
- **MCP SSE/Streamable HTTP 自动连接**：`connectStdioServer` 重命名为 `connectServer`，`Prepare()` 对 `sse` 和 `streamable_http` 传输类型无条件触发连接，与 `stdio auto_start` 对等，支持指数退避重连。
- **WebUI 全面重构**：
  - 侧边栏 260px 宽，品牌区渐变 Logo，卡片式 Agent 下拉选择器（含状态指示点）
  - 消息区：助手头像渐变圆圈、消息 fadeInUp 动画、时间戳悬停显示、工具调用卡片左边框颜色区分（成功/失败/进行中）、思考过程块紫色主题加耗时标签
  - Markdown 代码块：语言标签 + 一键复制按钮，暗色模式采用 GitHub Dark 配色（`#0d1117`）
  - 输入区：textarea 自动扩展（1–6 行）、附件占位按钮、连接状态改为右下角极小彩色点
  - 会话列表：操作按钮悬停才显示，当前会话左侧 3px 彩色竖条，标题渐变淡出
  - 设置面板改为右侧滑出抽屉（`el-drawer`），保留所有原有配置 tab
  - 欢迎页：90px 精致 Logo，个性化双行问候（含 Agent 名称），hint 卡片加 emoji 图标

### 修复

- **WebUI 流式路由排除**：`restWriteDeadlineMiddleware` 流式路径排除条件从 `/ws` 修正为实际路由后缀 `/stream`，避免 WebSocket 路由被错误地设置写超时。

---

## [0.3.4] - 2026-10-15

### 新增

- **WebUI LLM 配置增强**：Agent 表单新增 Temperature 滑块（0–2）、Thinking 开关+预算配置、工具/技能多选（含全选/清空）、模型能力标签面板、系统提示字数统计。

### 修复

- **WS 每连接 turn 上限**：新增 `wsMaxOutstandingTurns = 100` 常量并通过 `atomic.Int32` 实时计数，超限时返回 `"too many outstanding turns"` 错误，防止客户端快速发送大量 Turn ID 耗尽 goroutine。
- **REST 路由写截止时间**：新增 `restWriteDeadlineMiddleware`，对非流式 REST 路由设置 per-request `WriteDeadline`（来自 `config.HTTPConfig.WriteTimeout`），SSE/WS 路由跳过。
- **Session Delete 释放工具信号量**：`session.Manager.Delete` 完成后调用 `toolReleaser.ReleaseSession(sessionID)`，释放 per-session 工具并发信号量，防止 `sessions` 映射无限累积。

---

## [0.3.3] - 2026-10-08

### 新增

- 配置热更新：文件监听，支持 providers / tools / skills / agents / auth / session / log 热字段原子重载；结构性字段提示重启。
- WebUI 在线改配置：支持直接在界面新增/编辑/删除 Provider（含模型详细参数）和 Agent，保存后热生效。
- 运行时模型选择：会话级 provider/model 覆盖，通过 POST `/api/v1/sessions/{id}/model` 切换，WebUI 顶部选择框实时生效。
- 密钥脱敏展示：`MaskSecret` 支持 `both/prefix/suffix[:N]` 三种模式，API 响应和 WebUI 配置视图均脱敏。
- 思考预算继承：`thinking.enabled=true` 时缺省 budget 继承 `max_output`，WebUI 已适配留空提示。

### 修复

- 工作目录/配置发现：`$YAA_HOME` > `$YAA_WORK_DIR` > `<home>/yaa` 优先级，配置文件搜索顺序规范化。
- 配置 `update` 时省略字段视为删除（全量 PUT 语义），masked 值保持原密钥不变。

---

## [0.3.2] - 2026-09-25

### 新增

- Process Tool：后台进程管理工具（默认关闭），支持 start / list / logs / stop，Turn 无关生命周期。
- Git Tool：受限子命令白名单，支持 status / log / diff / show 等只读操作。
- File Search Tool：全文正则搜索，支持路径白名单、Git-ignore、结果截断。
- HTTP Tool：带域名白名单/黑名单的 HTTP 请求工具，限制重定向和响应大小。
- MCP Client：stdio / SSE / Streamable HTTP 三种传输；工具发现、代理注册、心跳、指数退避重连。
- MCP Server：将 Yaa! Tool 暴露为 MCP Tool（Streamable HTTP + stdio），支持 Origin 校验。
- Plugin 系统：进程外 gRPC 插件，Manifest 校验，安全握手，能力协商，重启限制。

---

## [0.3.1] - 2026-09-15

### 新增

- Memory 系统：Agent 级长期记忆，SQLite 存储，TTL，关键词/向量（可选）检索，session → global 提升。
- Planner：LLM 驱动的多步规划执行，DAG 步骤验证，并发度/重试/步数上限可配。
- Auth：Static Token / JWT 认证，RBAC（viewer/operator/admin），非回环监听强制要求认证。
- Skill 系统：启动期 SKILL.md 扫描，依赖绑定，Prompt 注入。

---

## [0.3.0] - 2026-09-01

### 新增

- Tool 系统：统一接口，注册/执行/超时/重试/并发控制；内置 shell / http / file / config_query 等工具。
- 多 Provider 支持：OpenAI（兼容接口）、Claude、Gemini、Ollama。
- Session 完整生命周期：状态机（created/active/paused/closed）、FIFO 排队、持久化（SQLite）、恢复。
- 流式对话：SSE（`GET /events`）+ WebSocket（`GET /stream`）双通道，心跳、重连、取消。
- Context 窗口管理：截断、压缩策略，context reserve 保留。
- WebUI：ChatGPT 风格对话界面，Agent/Session 管理，模型选择，主题切换。

---

## [0.2.0] - 2026-08-15

### 新增

- 基础对话流程（非流式 POST /messages）。
- Provider 层：OpenAI Chat/StreamChat 接口，重试封装。
- Session 基础 CRUD + 消息历史持久化。

---

## [0.1.0] - 2026-08-01

### 新增

- 项目初始化：go.mod、Makefile、CI（GitHub Actions）。
- Runtime 生命周期：start / stop / graceful shutdown，信号处理。
- Config 加载与校验：YAML/JSON/TOML 多格式，环境变量扩展。
- Storage 层：SQLite + 内存实现，KV 接口。
- HTTP Server：路由、中间件（RequestID / Recovery）、统一 JSON envelope。
- 健康检查：`GET /api/v1/health`（含 readiness 状态，未就绪返回 503）。
- 结构化日志：级别动态控制。
