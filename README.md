# DagForge

> **Programmable Cloud-Native CI/CD & Release Orchestration Platform powered by Dagger, PostgreSQL, and Temporal.**
>
> 一个以 **Dagger（BuildKit DAG）** 为构建执行引擎、**PostgreSQL** 为控制面核心、**Temporal**（渐进式可选）为长周期发布编排层的云原生 CI/CD 平台。

[![Status](https://img.shields.io/badge/status-architecture%20%26%20design-blue)](#roadmap)
[![Stack](https://img.shields.io/badge/stack-Go%20%7C%20Dagger%20%7C%20PostgreSQL%20%7C%20Temporal%20%7C%20OTel-00ADD8)](#architecture-overview)
[![Target](https://img.shields.io/badge/cloud--native-k3s%20%7C%20ArgoCD%20%7C%20Harbor%20%7C%20Gateway%20API-326CE5)](#ecosystem-integration)

---

## 1. 项目意图（Why DagForge?）

传统云原生研发工具链（如 `Jenkins + Harbor + SonarQube + ArgoCD + DevLake`）在实际落地中长期存在四个核心痛点：

1. **YAML / Groovy 地狱与“推送试错”循环**：流水线逻辑被锁在难以单测、难以复用的 `Jenkinsfile` 或平台私有 YAML 中，开发者改一行构建脚本必须 `git push` 等 CI 跑完才能验证。
2. **粗粒度缓存与低效构建**：传统 CI 多为 Job 级目录打包缓存（上传/下载对象存储）或宿主机残留状态（脏环境风险），在多语言 Monorepo 中增量构建依然缓慢。
3. **重计算构建与长周期发布混为一谈**：构建镜像、跑集成测试属于**短周期、无状态、重计算 DAG**；而多方审批、发布窗口控制、渐进式灰度观察（10% → 50% → 100%）与异常自动回滚属于**长周期、有状态的业务流程**，传统 CI 引擎重启即丢状态。
4. **可观测性割裂**：只有线性文本日志，难以直观看到并发分支、耗时瓶颈以及具体哪些构建节点命中了缓存。

**DagForge 的核心目标不是“重复造一个替代所有组件的大而全平台”，而是做精准的架构重构：**
* **精准替代 `Jenkins`**：用 **Dagger（BuildKit DAG）** 重构构建执行层，彻底告别 YAML/Groovy 与插件地狱，实现**本地与 CI 100% 一致**与**指令级内容寻址缓存**。
* **补齐 Dagger 缺乏的平台控制面**：基于 **PostgreSQL** 实现多租户控制面、Webhook 幂等、`SKIP LOCKED` 分布式调度、**缓存亲和性路由**、凭据安全加密与 **OpenTelemetry DAG 瀑布流追踪**。
* **渐进引入 `Temporal` 负责 CD 发布编排**：将“审批门禁 / 临时预览环境 TTL / 灰度指标巡检 / Saga 自动回滚”建模为持久化工作流（Durable Execution），服务宕机不丢状态。
* **深度协作现有云原生生态**：不取代 `ArgoCD`（保留 GitOps 终态收敛）、`Harbor`（镜像与 BuildKit 远端缓存仓库）、`SonarQube`（代码质量治理）、`Apache DevLake`（DORA 效能度量）和 `Traefik + Gateway API`（标准权重灰度切流）。

---

## 2. 与主流 CI/CD 系统对比

| 维度 | Jenkins | GitHub Actions / GitLab CI | Tekton / Argo Workflows | **DagForge（本项目）** |
| :--- | :--- | :--- | :--- | :--- |
| **流水线定义** | Groovy DSL（强绑定插件） | 平台私有 YAML（难复用、难单测） | K8s CRD YAML（极度繁琐） | **通用编程语言（Go / TS / Python）**，强类型 Dagger Module |
| **本地调试体验** | 极差（强依赖宿主机环境） | 差（改 YAML → `git push` 试错） | 差（依赖完整 K8s 集群） | **本地与 CI 100% 一致**，失败一键生成本地复现命令 |
| **缓存粒度** | 宿主机目录残留（易污染） | Job 级粗粒度目录缓存 | PVC / 对象存储中转，Pod 启动开销大 | **BuildKit CAS 内容寻址指令级缓存** + **PG 缓存亲和调度** |
| **并发编排** | 手动维护 `parallel` | 手动声明 `needs:` 静态图 | 手动编排 DAG Task | **隐式 DAG 自动并行**，无依赖分支自动并发求值 |
| **可观测性** | 纯文本日志 | 按 Step 折叠的纯文本日志 | 拼接多 Pod 日志 | **原生 OpenTelemetry Trace**：节点耗时、并行瀑布流、`CACHED` 标识 |
| **长周期 CD 编排** | 弱（重启易丢状态） | 较弱（灰度与回滚编排受限） | 中等（依赖 K8s Controller） | **Temporal 持久化工作流**：Signal 审批、Timer 灰度窗口、Saga 回滚 |

---

## 3. 架构全景（Architecture Overview）

```mermaid
flowchart TB
    Dev["开发者 (Local Dagger CLI / Web UI)"] -->|一键本地复现 / 手动触发 / 审批| CP
    Git["GitHub / GitLab Webhook"] -->|HMAC 验签 + 幂等入队| CP

    subgraph DagForge["DagForge 平台核心"]
        CP["Control Plane (Go API + OTLP Receiver + SSE)"]
        PG[("PostgreSQL 16+<br/>Metadata / SKIP LOCKED Queue<br/>Cache Affinity Index / OTel Spans")]
        TMP["Temporal Server (可选 CD 编排层)<br/>Approvals / Canary Timers / Saga Rollback"]
        W1["Runner Agent A<br/>Persistent Dagger Engine (BuildKit CAS)"]
        W2["Runner Agent B<br/>Persistent Dagger Engine (BuildKit CAS)"]
    end

    CP <--> PG
    CP <--> TMP
    TMP -.->|复用存储| PG
    CP -->|缓存亲和调度 + Lease 心跳| W1
    CP -->|缓存亲和调度 + Lease 心跳| W2
    W1 -->|OTLP Spans & Logs| CP
    W2 -->|OTLP Spans & Logs| CP

    subgraph Ecosystem["现有云原生工具链协作 (k3s)"]
        Harbor["Harbor + Trivy<br/>OCI Registry & BuildKit Remote Cache"]
        Sonar["SonarQube<br/>SAST & Quality Gate"]
        Argo["Argo CD<br/>GitOps 状态收敛 & Drift 自愈"]
        GW["Traefik + Gateway API<br/>HTTPRoute 权重灰度 10%→50%→100%"]
        DevLake["Apache DevLake + Grafana<br/>DORA 指标 & 缓存命中率大盘"]
    end

    W1 -->|Push Image & Remote Cache| Harbor
    W1 -->|sonar-scanner| Sonar
    TMP -->|更新 GitOps 仓库 / Wait Sync| Argo
    Argo -->|同步部署与权重| GW
    CP -->|上报构建/部署/回滚事件| DevLake
```

> 深入的设计权衡、数据库调度模型与安全隔离机制请阅读：
> * 📘 [docs/architecture.md](docs/architecture.md) — 完整系统架构设计与核心模块拆解
> * 📄 [ADR-0001: 为什么选择 Dagger 而非 YAML DSL 或 DinD](docs/adr/0001-dagger-over-yaml-and-dind.md)
> * 📄 [ADR-0002: PostgreSQL 任务队列与 Temporal 编排的清晰边界](docs/adr/0002-postgresql-queue-and-optional-temporal.md)
> * 📄 [ADR-0003: 为什么只替换 Jenkins 而与 ArgoCD / Harbor / SonarQube / DevLake 协作](docs/adr/0003-replace-jenkins-collaborate-with-argocd.md)

---

## 4. 五大核心特色（充分释放 Dagger 能力）

1. **零 YAML 与 Dagger Introspection 动态发现**：直接解析业务仓库的标准 Dagger Module，根据 Git 事件自动触发，并在 Web UI 中基于函数强类型签名动态生成手动触发参数表单。
2. **PostgreSQL 缓存亲和性调度（Cache-Affinity Scheduler）**：多 Worker 场景下基于 `(repo_id, branch, module_hash)` 亲和度、并发槽位与磁盘水位打分调度，避免 BuildKit 本地缓存失效，并结合 Harbor 作为远端缓存兜底。
3. **原生 OTel DAG 瀑布流（Mini Dagger Cloud）**：内置 OTLP Receiver 实时采集 Dagger Engine 的 OpenTelemetry Span 与日志，经 SSE 实时渲染并发节点耗时与 `CACHED` 命中状态。
4. **一键本地复现（One-Click Local Repro）**：任意失败构建自动生成精确绑定 Commit SHA 与参数的 `dagger call ...` 命令（Secret 自动脱敏占位），开发者本地秒级复现 CI 失败现场。
5. **端到端安全凭据与持久化 CD 编排**：Secret 经信封加密存库后通过 Dagger 原生 `Secret` 注入（防落盘、防写入 BuildKit 缓存、防日志泄露）；长周期发布交由 Temporal 实现动态多方审批、Gateway API 渐进式灰度巡检与 Saga 自动回滚。

---

## 5. Monorepo 结构规划

本仓库采用 Monorepo 结构，同时包含 **DagForge CI/CD 平台本体** 与 **云原生复杂发布靶子项目 `PulseGate`**（用于端到端演示、缓存基准测试与灰度回滚演练）：

```text
dagforge/
├── README.md                                 # 项目总览与意图
├── docs/
│   ├── architecture.md                       # 完整架构设计与数据流详解
│   └── adr/                                  # 关键架构决策记录 (Architecture Decision Records)
│       ├── 0001-dagger-over-yaml-and-dind.md
│       ├── 0002-postgresql-queue-and-optional-temporal.md
│       └── 0003-replace-jenkins-collaborate-with-argocd.md
├── platform/                                 # [规划中] DagForge 平台本体 (Go + PG + Temporal + Web UI)
│   ├── cmd/                                  # control-plane / worker-agent 入口
│   ├── internal/                             # webhook / scheduler / otel / secrets / temporal
│   ├── web/                                  # React/Next.js DAG 瀑布流与审批台
│   └── deploy/                               # k3s Helm Chart / Docker Compose
└── examples/
    └── pulsegate/                            # [规划中] 云原生多语言 API/AI 流量网关与计费靶子项目
        └── README.md                         # 复杂发布链路设计（Protobuf/多语言/DB 迁移/Canary/回滚）
```

---

## 6. 靶子项目：`PulseGate` 复杂发布场景

为充分验证 DagForge 的多语言缓存与复杂发布能力，仓库内置了精简但发布链路极重的云原生靶子项目 [`examples/pulsegate`](examples/pulsegate/README.md)（多租户 API / AI 流量网关与计费平台）：

* **多语言 Monorepo + 共享契约**：`Go` 数据面网关 + `Python/Rust` 异步计费 Worker + `React` 控制台 + `Protobuf` 契约（`buf breaking` 检查）。
* **Dagger 沙箱集成测试**：利用 Dagger `Service` 自动拉起临时 PostgreSQL + Redis，并发 PR 零端口冲突。
* **软件供应链安全**：`BuildKit 多架构构建 → Syft SBOM → Trivy 漏洞扫描 → Cosign 签名 → 推送 Harbor`。
* **复杂 CD 灰度与自动回滚**：数据库 Expand-Contract 预迁移 → 动态条件审批（高危 CVE / DDL 需安全或 DBA 批）→ 基于 Gateway API `HTTPRoute` 的 `10% → 50% → 100%` 渐进式灰度 → Prometheus 5xx/P99 巡检 → **内置故障注入开关演示 Saga 秒级自动回滚**。

---

## 7. 演进路线图（Roadmap）

- [x] **Phase 0：架构设计、竞品分析与 ADR 沉淀**
  - 完成系统边界划分、与现有 k3s 工具链集成方案及靶子项目发布流设计
- [ ] **Phase 1：核心 CI 闭环（Dagger + PostgreSQL）**
  - GitHub Webhook 验签与幂等、PG `SKIP LOCKED` 队列与租约回收、Worker 执行 Dagger Module、加密 Secret 注入、Commit Status 回写
- [ ] **Phase 2：Dagger 特色能力拉满（OTel + 缓存亲和 + 本地复现）**
  - 内置 OTLP Receiver + SSE 实时 DAG 瀑布流 UI、多 Worker 缓存亲和调度算法、Dagger Function 动态表单发现、一键本地复现命令生成
- [ ] **Phase 3：持久化 CD 编排与生态打通（Temporal + ArgoCD + DevLake）**
  - 引入 Temporal 编排多方审批 / PR 临时环境 TTL / Gateway API 灰度巡检 / Saga 自动回滚、接入现有 Harbor / SonarQube / ArgoCD / DevLake Webhook
- [ ] **Phase 4：基准测试与量化对比**
  - 产出 `Jenkins vs DagForge`、`冷启动 vs BuildKit 热缓存`、`随机调度 vs 缓存亲和调度` 三组实测压测数据与演示录屏

---

## License

Apache License 2.0
