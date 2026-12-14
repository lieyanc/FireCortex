# FireCortex Cloud Agent Runtime 架构设计

本文档定义 FireCortex **云端 Agent Runtime、持久化工作区（Workspace / 云盘）与按需轻量 Shell 沙箱**的总体架构、仓库边界、核心协议契约、安全红线与受限资源容量模型。

> **核心设计原则：** FireCortex 主仓只沉淀**100% 通用的“外置大脑”平台能力**；所有面向特定组织（如高校、企业）的私有身份对接、内部业务数据源和品牌部署配置，均通过标准协议（OIDC、MCP、`config.json`）外置到独立私有仓库，确保主仓保持精简与长期可维护。

> **实现状态：** Phase 0（MCP `signed_jwt` 用户身份断言与 JWKS）、Phase 1（`sandboxd` 独立引擎）、Phase 2（FireCortex 通用 Agent Runtime、Workspace 与 Web 工作区 UI）及 Phase 3（自动化红队对抗套件、300 并发压测基准、systemd 加固单元与生产运维手册）均已落地。运维与上线加固请参考 [Agent Runtime 生产运维与安全手册](./AGENT_RUNTIME_RUNBOOK.md) 与 [sandboxd/README.md](../sandboxd/README.md)。

---

## 1. 背景与设计目标

FireCortex 的长期定位是**单二进制纯 Go（`CGO_ENABLED=0`）多用户 AI 工作台与外置大脑**（见 [README.md](../README.md) 与 [多端架构](./ARCHITECTURE.md)）。在推进 Roadmap 中的 `Agent runtime` 时，需要同时满足以下目标：

1. **全云端、多端协同**：用户通过手机或电脑浏览器即可下发任务、查看持久化云盘文件、审批敏感操作并断线续看长时 Agent 执行进度。
2. **极致资源利用率**：在受限硬件（参考基线：**32 核 / 128 GB RAM**）上承载**万级注册用户、峰值上百并发对话**，避免“一会话一常驻容器/VM”导致的内存枯竭。
3. **多租户强安全隔离**：默认假设运行环境存在高对抗性用户（如好奇尝试提权、Fork Bomb、写爆磁盘、扫描内网、Prompt Injection 诱导越权等）。
4. **组织私有业务零侵入**：对接外部统一身份认证（如老式 CAS/私有 SSO）与内部业务系统（如教务、OA、知识库、ERP）时，**不向 FireCortex 主仓引入任何组织专属代码**。

---

## 2. 关键技术选型决策（ADR）

### ADR-01：为什么不直接采用 OpenShell 作为底层沙箱控制面

[OpenShell](https://github.com/ai-openshell/openshell) 面向的是“把自治 Agent 完整放入沙箱运行，在允许其联网并使用外部凭据的前提下防数据/密钥外泄”的场景（Gateway + 每沙箱 companion Supervisor + 代理/策略形式化验证链路）。

在本架构场景下不直接将其作为默认底座，原因有三：

1. **资源开销偏重**：每沙箱附加 Supervisor 与中介链路，在 32C/128G 高并发密度下浪费显著内存与调度开销。
2. **定位不匹配**：本架构中“内部数据与凭据访问”全部收敛在沙箱外部的受控 Tool/MCP 层完成，**Shell 沙箱默认彻底断网**，不需要为每个沙箱维持复杂的出网策略代理与动态审批引擎。
3. **文件持久化摩擦**：独立于沙箱生命周期的用户持久云盘需要额外绕过或关闭资源准入机制。

> **借鉴要点**：保留 OpenShell 的核心安全思想——**默认拒绝（fail-closed）**、**真实凭据永不进入沙箱**、**内核级最小权限约束**。

### ADR-02：为什么不在 FireCortex 内硬嵌 DeepSeek Harness（`dsh`）

DeepSeek Harness（`dsh`）基于 Node.js/TypeScript 与 Cordis 插件微内核，强项在于单工作区下的插件化组合与统一轨迹。但不应将其直接嵌进 FireCortex 主仓：

1. **双运行时分裂**：FireCortex 的对话循环、流式 Trace、内容审核、模型路由与计费台账全部基于 Go 实现（`backend/internal/application/conversation`）；硬塞 Node.js 运行时会造成鉴权、计费、审核、事件流双份适配。
2. **多租户内存开销**：若按活跃会话拉起多个 Node.js 进程，在 128 GB 内存下会迅速挤占沙箱资源池；纯 Go 协程承载数百并发对话与 SSE 推送的内存成本远低于 Node.js。
3. **部署与维护破坏**：破坏 FireCortex 纯 Go 单二进制部署模型，显著增加构建、运维与依赖维护成本。

> **借鉴要点**：在 FireCortex 的 Go Agent Runtime 中直接吸收 `dsh` 的两项核心抽象：
> - **Capability Seams**：将 `workspace/fs`、`sandbox/exec`、`mcp/tool` 全部定义为 `internal/ports/*` 接口，可插拔替换底层实现；
> - **Append-Only Trajectory**：以可追加、可按游标续传的结构化事件流记录 Agent 多步规划、工具调用、人工确认与产物输出，天然支持手机切后台断线续看与审计回放。

### ADR-03：三仓解耦边界（通用核心与私有集成彻底分离）

为防止组织定制污染 FireCortex 主仓，将整个平台划分为三个独立仓库/边界：

| 仓库 / 组件 | 属性 | 职责范围 | 禁止放入的内容 |
| --- | --- | --- | --- |
| **`FireCortex`**（本仓库） | 通用开源主仓 | 账号/OIDC/RBAC、内容审核、模型路由与配额、RAG/知识库、通用 Agent Runtime、Workspace 前端视图、MCP 用户身份签名透传、`sandboxd` 客户端协议 | 任何组织专属 SSO 适配器、内部业务接口解析、硬编码组织字段/文案 |
| **`sandboxd`**（独立通用子项目，Go/Rust） | 通用开源引擎 | 多租户持久化配额云盘、按需 Shell 沙箱预热池与调度器（`gVisor`/`nsjail`/Firecracker）、`cgroups v2` 与磁盘/Inode 配额执行 | 业务逻辑、大模型调用、组织身份认证 |
| **`<org>-ai-integration`**（私有部署仓库） | 组织私有仓库 | 非标 SSO → 标准 OIDC 桥接器（如 CAS Bridge）、内部业务 MCP Server（教务/图书馆/OA 等）、`config.json`（含 `branding.*` 白标配置与配额策略）、部署编排 | 复制或魔改 FireCortex 主仓源码 |

---

## 3. 总体架构与请求分流

```mermaid
flowchart TB
  Client["Web / Mobile / Desktop Browser"]

  subgraph OrgPrivate["组织私有集成层 (独立私有仓库)"]
    SSOBridge["SSO-to-OIDC Bridge<br/>(CAS / SAML / 私有认证 → 标准 OIDC)"]
    OrgMCP["Internal Data MCP Server<br/>(教务 / 图书馆 / OA / 内部数据)"]
  end

  subgraph Core["FireCortex 通用主仓 (单二进制纯 Go)"]
    Gateway["HTTP / SSE / Auth / RBAC / Moderation / Billing"]
    AgentLoop["Generic Agent Runtime<br/>(多步规划 / Trajectory / HITL 确认)"]
    LLMRouter["Model Router & Providers"]
    MCPClient["MCP Client<br/>(可选签名透传当前用户身份)"]
    WSClient["Workspace & Sandbox Client<br/>(ports/workspace & ports/sandbox)"]
  end

  subgraph SandboxEngine["sandboxd 独立执行引擎 (同机 Unix Socket 或独立节点 mTLS)"]
    FSService["Workspace FS Service<br/>(os.OpenRoot 防逃逸 + 磁盘/Inode 配额)"]
    Scheduler["Sandbox Pool Scheduler<br/>(并发槽位限流 + Warm Pool + Idle LRU)"]
    Sandbox["按需断网沙箱<br/>(gVisor runsc / containerd, --network=none)"]
    Storage[("用户持久云盘存储<br/>XFS/ext4 Project Quota")]
  end

  Client -->|"HTTPS / SSE"| Gateway
  Gateway -.->|"标准 OIDC"| SSOBridge
  Gateway --> AgentLoop
  AgentLoop --> LLMRouter
  AgentLoop --> MCPClient
  AgentLoop --> WSClient

  MCPClient -->|"Streamable HTTP + 签名用户断言"| OrgMCP
  WSClient -->|"① 文件读写/列表/搜索 (零沙箱开销)"| FSService
  WSClient -->|"② Shell / 代码执行 (按需租借)"| Scheduler

  FSService --> Storage
  Scheduler --> Sandbox
  Sandbox -.->|"仅挂载当前用户目录 /workspace"| Storage
```

### 核心设计思想：思考、文件、Shell 三者解耦

1. **对话与思考常驻外置**：LLM 推理等待与状态流转全部在轻量 Go 协程与 PostgreSQL/Redis 中完成，不占用任何沙箱计算资源。
2. **文件读写与 Shell 执行分流**：
   - 纯文件操作（读取、写入、列目录、全文搜索、网页云盘上传下载）直接由 `sandboxd` 的 **Workspace FS Service** 处理，**不拉起任何容器或沙箱**；
   - 只有真正触发 `shell_exec` / 运行脚本 / 编译等工具时，才向 **Sandbox Pool Scheduler** 按需租借一个沙箱。
3. **内部数据与 Shell 彻底隔离**：
   - 内部业务查询全部由 FireCortex 外部的 **MCP Server** 以当前登录用户本人权限执行，结果返回给 Agent（必要时写入该用户云盘供脚本分析）；
   - Shell 沙箱内**永远不注入内部凭据，且默认彻底断网**。

---

## 4. FireCortex 主仓的通用扩展设计

FireCortex 现有代码已具备生产级基础能力，可直接复用：

- 身份与 OIDC/OAuth2：`backend/internal/infra/identityprovider`、`backend/internal/domain/user/types.go`（`IdentityProvider` / `UserIdentity`）
- 白标品牌：`config.json` 中 `branding.*`（见 [BRANDING.md](./BRANDING.md)）
- 内容审核、计费额度、审计日志、多通道模型路由、知识库 RAG：`backend/internal/application/{contentmoderation,billing,audit,channel,modelrouter,knowledgebase}`
- MCP Streamable HTTP 客户端：`backend/internal/ports/mcp/contract.go`、`backend/internal/infra/mcp/client.go`

按 [AGENTS.md](../AGENTS.md) 的 **extension-first / new-file-first** 原则，主仓仅需以新增独立包和极小 Hook 点的方式补齐以下三项通用能力：

### 4.1 通用 MCP 签名用户身份透传

目前 `backend/internal/infra/mcp/client.go` 在 `tools/call` 中已通过 `_meta` 传递 `user_id`、`conversation_id`、`request_id`，但下游独立服务无法验证来源真实性，也无法直接获得外部身份标识（如 OIDC `sub`）。

建议在 MCP Server 配置中增加完全通用的可选字段：

- `user_assertion_mode`：`none`（默认）| `signed_jwt`
- `user_assertion_audience`：目标 MCP Server 标识（可选，默认 Server URL origin）
- `user_assertion_provider_slugs`：允许透传哪些外部身份源的 `ProviderSubject`（避免向无关 MCP 暴露用户外部标识）
- `request_timeout_ms`：单 Server 级超时覆盖（突破当前固定的 10s 默认值，支撑长耗时外部工具）

启用 `signed_jwt` 后，FireCortex 在发起 MCP 请求时附带短期（如 60s TTL）签名头 `X-FireCortex-User-Assertion`（HS256/EdDSA，密钥/公钥通过管理后台或 JWKS 同步给受信任 MCP Server），Payload 示例：

```json
{
  "iss": "firecortex",
  "aud": "https://campus-mcp.internal",
  "iat": 1765010000,
  "exp": 1765010060,
  "jti": "req_01J...",
  "user_id": 1024,
  "role": "user",
  "identities": [
    {
      "provider": "campus-oidc",
      "subject": "2023001234"
    }
  ],
  "conversation_id": 8842,
  "request_id": "req_01J..."
}
```

> **安全边界**：该特性默认关闭，仅可由管理员对显式受信任的内部 MCP Server 启用；严禁向任意第三方公网 MCP 透传用户身份。

### 4.2 `FireCortex ↔ sandboxd` 端口契约

在 FireCortex 中新增 `backend/internal/ports/workspace` 与 `backend/internal/ports/sandbox`（以及 `backend/internal/infra/sandboxd` 客户端适配器），主仓本身不耦合任何宿主机容器/内核调用逻辑，继续保持 `CGO_ENABLED=0` 纯 Go 单二进制。

核心契约分为三组 RPC（HTTP/JSON 或 gRPC，支持本机 Unix Socket 或远程 mTLS）：

1. **Workspace FS 接口（零沙箱开销）**
   - `ListEntries(userID, path, depth)`
   - `ReadFile(userID, path, offset, limit)`
   - `WriteFile(userID, path, content, createDirs)`
   - `DeleteEntry(userID, path, recursive)`
   - `MoveEntry(userID, src, dst)`
   - `SearchFiles(userID, query, glob)`
   - `GetQuota(userID)` → `{ usedBytes, maxBytes, usedInodes, maxInodes }`
2. **Sandbox Execution 接口（按需租借与复用）**
   - `Exec(userID, sessionID, req)`：调度器自动检查该 `(userID, sessionID)` 是否已有活跃沙箱；无则从预热池租借并挂载该用户云盘后执行；返回 `exitCode`、截断保护后的 `stdout`/`stderr`、耗时、资源用量与产物变更摘要。
   - `ExecStream(...)`：流式返回命令输出，便于前端实时展示终端进度与用户手动中止（Cancel / SIGKILL）。
   - `ReleaseSession(userID, sessionID)`：主动释放会话绑定的沙箱（云盘文件保持不动）。
3. **Health & Capacity 接口**
   - `Stats()`：返回预热池数量、活跃沙箱数、排队长度、磁盘与内存水位，供 FireCortex 管理后台监控展示。

### 4.3 通用 Agent Runtime 与前端 Workspace 视图

- **能力声明门禁**：遵循 [ARCHITECTURE.md](./ARCHITECTURE.md) 第 4 节，在 `GET /api/v1/capabilities` 中新增 `agentWorkspace` 能力位（默认随配置开启；未配置 `sandboxd` 时返回 `false`，前端自动隐藏云盘与 Shell 入口，不影响传统轻量部署）。
- **长时后台执行与断线续传**：Agent Run 在服务端后台独立于单个 HTTP 连接运行，事件写入 Append-Only Trajectory（PG + Redis Pub/Sub），手机切换应用或网络中断后通过 `last_event_id` 无缝续流。
- **人工确认（HITL）**：对高风险外部写入工具（如发邮件、提交审批表单）支持暂停 Run 并在网页端弹出结构化确认卡片，审批通过后再继续下一轮工具调用。
- **前端 Workspace UI**：在聊天主界面右侧提供可折叠工作区抽屉（移动端为独立 Tab），包含云盘目录树、上传/下载、常见产物（Markdown/图片/表格/HTML/PDF）在线预览与只读执行日志面板。

---

## 5. 独立引擎 `sandboxd` 详细设计

`sandboxd` 是实现“**受限资源高密度 + 高对抗学生/租户防瞎搞**”的核心引擎，建议用 Go（或 Rust）编写，独立部署运行。

### 5.1 沙箱引擎选型

| 方案 | 内核隔离级别 | 单沙箱额外内存 | 交付延迟（配合预热池） | 推荐定位 |
| --- | --- | --- | --- | --- |
| **`gVisor (runsc)` + 直连 `containerd`** | **用户态内核（强防宿主机内核提权）** | ~20–30 MB | < 50 ms（预热认领） / ~200 ms（冷启） | **默认首选**：安全与密度的最佳平衡，无需预留大块 VM 内存 |
| **Firecracker MicroVM + 快照恢复** | 硬件虚拟化独立内核 | ~25–40 MB + 按需页 | ~100 ms（快照恢复） | 备选：宿主机为支持 KVM 的物理机且需最高级硬件隔离时采用 |
| **`nsjail` / `bubblewrap` + `cgroups v2` + `seccomp`** | 共享宿主机内核 | < 5 MB | ~10–20 ms | 备选：极致低资源，但需承担宿主机内核 CVE 风险（须禁用 `io_uring`/`bpf`/`userfaultfd`/`ptrace`） |

### 5.2 沙箱生命周期状态机

避免“单条命令创建并销毁沙箱”（既慢又丢失临时上下文），采用 **Warm Pool + 活跃窗口复用 + 空闲回收 + LRU 驱逐**：

```mermaid
stateDiagram-v2
  [*] --> Warm: 后台维持 5-10 个干净预热容器
  Warm --> Active: 首次触发 Exec 认领并绑定当前用户云盘 /workspace
  Active --> Active: 同一会话连续执行命令 (exec 复用环境)
  Active --> Idle: 无命令活动达空闲阈值 (如 2-3 分钟)
  Idle --> Active: 会话再次发起 Exec 快速恢复
  Idle --> Reclaimed: 超出 Idle TTL 或全局槽位紧张触发 LRU 驱逐
  Active --> Reclaimed: 异常 OOM / 违规强杀 / 用户主动释放
  Reclaimed --> [*]: 销毁容器与 tmpfs (用户云盘数据独立持久化留存)
```

- **镜像预置策略**：构建一份覆盖 90% 高频需求的只读基础镜像（Python 科学计算/数据分析栈、Node.js、GCC/G++、常用 CLI、Pandoc 等），避免每个用户重复安装依赖消耗 CPU 和磁盘 I/O。
- **公平调度**：限制**每个用户同时最多占用 1 个活跃沙箱**，防止单个用户多标签页耗尽全局并发槽位；全局槽位打满时优先驱逐最久未活跃的 `Idle` 沙箱，其次进入有界等待队列（超时返回明确排队提示）。

### 5.3 多租户防瞎搞六条安全红线

1. **默认彻底断网（`--network=none`）**
   - 沙箱无网卡、无 DNS、无出网路由，一刀切阻断内网扫描、SSRF 攻击内部系统、对外 DDoS、反弹 Shell 与连矿池挖矿。
   - 若确有装包需求，仅通过宿主机受控 Unix Socket 代理白名单放行**内部只读镜像源（PyPI/npm/CRAN Mirror）**，阻断其他一切地址。
2. **磁盘容量 + Inode 双硬配额**
   - 严防 `yes > fill.txt` 或百万空文件打爆宿主机磁盘或 Inode 导致全站宕机。
   - 每个用户云盘目录启用 **XFS / ext4 Project Quota**（或 ZFS per-user dataset / 单用户稀疏镜像文件），硬限制如 `2 GB 容量 + 20,000 Inodes`；沙箱根文件系统 `read-only`，`/tmp` 挂载独立限容 `tmpfs`（如 `256 MB`、`nr_inodes=4096`）。
3. **`cgroups v2` 四维资源硬锁 + 超时**
   - `cpu.max`：单沙箱峰值上限 `1–2 核`，配合单次命令硬超时（如 `60s`）与单会话累计 CPU 时间上限；
   - `memory.max` + `memory.swap.max = 0`：单沙箱硬顶 `1–1.5 GB`，禁止吃宿主机 Swap，OOM 仅杀沙箱 cgroup 绝不波及宿主机；
   - `pids.max = 64~128`：彻底封死 Fork Bomb；
   - `io.max`：限制单沙箱读写吞吐/IOPS，防邻里干扰。
4. **严防符号链接逃逸（Symlink Escape）**
   - 因为外部 `Workspace FS Service` 和内部沙箱共享同一份用户云盘目录，恶意用户可能在沙箱内执行 `ln -s /etc/shadow /workspace/leak.txt`，再诱导外部 FS 服务替其读取宿主机文件。
   - **强制要求**：`sandboxd` 在宿主机读写用户云盘时，**必须全部通过 Go 标准库 `os.OpenRoot`（底层 `openat2(RESOLVE_IN_ROOT)`）锁定在单个用户根目录内**，严禁对沙箱可写目录直接拼接路径调用普通 `os.Open`。
5. **只读特权收敛**
   - 非 root 固定低权限 UID/GID 运行，全量 `cap-drop=ALL`，`no_new_privs=true`，禁止特权设备与宿主机 `/proc`/`/sys` 敏感路径暴露。
6. **全链路实名可审计**
   - 所有沙箱租借、命令内容、退出码、资源触发事件（OOM / 超时 / Quota 拒绝）均关联 `user_id`、`conversation_id`、`request_id` 写入审计日志。

---

## 6. 参考容量模型与组织私有部署方案

以**高校 10,000+ 师生、峰值 100–300 并发对话、单机 32 核 / 128 GB RAM** 为参考部署基线：

### 6.1 32C / 128 GB 资源预算表

峰值在线对话中，通常仅 **15%–25%** 在同一时刻实际执行 Shell 命令，其余时间处于 LLM 流式生成或用户阅读等待状态：

| 模块 | CPU 预算 | 内存预算 | 承载目标 |
| --- | --- | --- | --- |
| PostgreSQL (pgvector) + Redis | 4 核 | 12–16 GB | 万级用户元数据、Trajectory、知识库向量与缓存 |
| FireCortex 单二进制主服务 | 4 核 | 4–8 GB | 300–500 并发 SSE 对话、鉴权、审核、路由与 MCP 编排 |
| 私有适配服务（OIDC Bridge + 内部 MCP） | 2 核 | 2–4 GB | 身份转换与内部业务接口聚合 |
| 宿主机 OS 与 Page Cache 预留 | 2 核 | 16 GB | 保证宿主机与磁盘 I/O 稳定，防级联抖动 |
| **`sandboxd` 按需沙箱池** | **20 核** | **84–94 GB** | **60–120 个同时活跃沙箱**（单沙箱平均 RSS 300–500 MB，硬顶 1–1.5 GB），支撑 **300–500 峰值对话** |

> **关键运维观测指标**：在该配置下，真正的首要瓶颈通常会先出现在 **LLM 推理并发吞吐** 或 **磁盘 IOPS**，而非沙箱内存。上线后应重点监控：沙箱槽位命中率、等待队列 P95 延迟、磁盘 IOPS/Quota 触顶率、OOM 强杀频率。

### 6.2 私有集成层如何实现“主仓零侵入”（以高校场景为例）

在独立私有仓库 `<campus>-ai-integration` 中仅需维护三个极薄组件：

1. **SSO 桥接（`campus-sso-bridge`）**：若学校原生支持 OIDC，直接配置 FireCortex 身份源即可；若为老式 CAS/私有统一认证，在外部运行轻量 OIDC Bridge（Dex / Casdoor 或自研小服务）转为标准 OIDC，将学工号映射为标准 `sub` claim。
2. **校内数据服务（`campus-mcp-server`）**：实现 MCP Streamable HTTP 服务端，验签 `X-FireCortex-User-Assertion` 提取当前用户的学工号（`sub`），按最小权限代查课表、图书馆、校内通知、知识库等接口；写操作类工具在工具描述与 FireCortex 策略中标记为需 HITL 人工确认。
3. **白标与配额配置（`config.json`）**：通过 FireCortex 原生 `branding.*` 定制校名与校徽，通过现有权限组/计费配额模块为学生/教师配置差异化每日额度与模型路由。

---

## 7. 分阶段落地路线与当前状态

| 阶段 | 状态 | 目标 | 主要交付物 | 涉及仓库 |
| --- | --- | --- | --- | --- |
| **Phase 0：身份与内部数据打通** | 已完成 | 不改核心对话结构，先安全打通组织认证与内部数据 | 1. FireCortex 补齐 MCP `signed_jwt`（EdDSA/HS256 + JWKS）用户身份透传、服务级超时与工具审批标记<br/>2. 私有仓库按 [运维手册 §4](./AGENT_RUNTIME_RUNBOOK.md) 落地 OIDC Bridge + 内部数据 MCP Server | `FireCortex`<br/>`<org>-ai-integration` |
| **Phase 1：`sandboxd` 独立引擎 MVP** | 已完成 | 在单机 32C/128G 上跑通高密度、强安全按需沙箱与配额云盘 | 1. `os.OpenRoot` 配额云盘（Linux XFS/ext4 Project Quota + 原子逻辑双硬配额）<br/>2. `gVisor (runsc)` + `containerd` / `nsjail` / `dev-local` 驱动、预热池、断网、`cgroups v2` 四维限流与 LRU 驱逐<br/>3. JSONL 结构化审计日志与 Wire Contract v1 | `sandboxd` |
| **Phase 2：FireCortex 通用 Workspace 与 Agent Runtime** | 已完成 | 补全“外置大脑”云端工作空间与长时任务体验 | 1. `ports/workspace`、`ports/sandbox` 与 `infra/sandboxd` 纯 Go 客户端<br/>2. `agentWorkspace` 能力位、Append-Only Trajectory 断点续传与 HITL 审批流<br/>3. Web 端工作区云盘文件树、在线预览与终端输出面板 | `FireCortex` |
| **Phase 3：全链路对抗演练与上线加固** | 已完成 | 验证 1w+ 用户与高对抗场景下的稳定性 | 1. 自动化红队安全测试套件（`sandboxd/test/redteam` + `sandboxd/cmd/sandboxd-redteam`）<br/>2. 300 并发对话压测基准（`sandboxd/test/bench` + `sandboxd/cmd/sandboxd-bench`）<br/>3. FireCortex ↔ 真实 `sandboxd` 全链路 E2E 对抗测试（`backend/internal/application/agent/e2e_phase3_test.go`）<br/>4. 生产 systemd 单元（[deploy/sandboxd.service](../deploy/sandboxd.service)）与 [生产运维与安全手册](./AGENT_RUNTIME_RUNBOOK.md) | `FireCortex`<br/>`sandboxd` |
