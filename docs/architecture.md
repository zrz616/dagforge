# DagForge 系统架构深度设计

本文档系统阐述 **DagForge** 的架构分层、核心机制设计、与现有云原生集群组件（k3s / Harbor / ArgoCD / SonarQube / DevLake / Traefik Gateway API）的集成边界，以及复杂发布靶子项目 `PulseGate` 的端到端执行流。

---

## 1. 架构设计哲学：四层解耦

很多自研 CI/CD 系统之所以难以演进，是因为把**“怎么跑构建（执行面）”**、**“怎么调度与存储（控制面）”**、**“怎么管理跨天审批与灰度回滚（编排面）”**和**“怎么维护集群终态（GitOps 落地层）”**揉在了一个进程里。

DagForge 将其严格拆分为四个职责清晰的平面：

| 平面 | 核心技术 | 职责边界 |
| :--- | :--- | :--- |
| **执行面（Execution Plane）** | **Dagger Engine (BuildKit)** | 短周期、无状态、重计算的构建/测试/扫描 DAG；提供内容寻址缓存（CAS）、沙箱 `Service`、原生 OTel 埋点与本地一致复现。 |
| **控制面（Control Plane）** | **Go + PostgreSQL 16+** | 租户/仓库配置、Webhook 验签幂等、加密 Secret、分布式任务队列（`SKIP LOCKED`）、**缓存亲和性调度**、OTLP 采集与实时推送。 |
| **发布编排面（Orchestration Plane）** | **Temporal（渐进式可选）** | 长周期、有状态的 CD 发布状态机：人工审批 `Signal`、发布窗口与 PR 预览环境 `Timer`、灰度指标轮询、Saga 补偿回滚、跨重启断点续跑。 |
| **云原生生态层（Ecosystem Plane）** | **ArgoCD / Harbor / SonarQube / DevLake / Gateway API** | 各司其职：Harbor 管制品与远端缓存，SonarQube 管代码质量，ArgoCD 管 K8s GitOps 终态收敛，Traefik Gateway API 管灰度流量权重，DevLake 管 DORA 度量。 |

---

## 2. 控制面与调度核心设计（PostgreSQL-First）

### 2.1 为什么用 PostgreSQL 作为控制面唯一事实源？
在早期与中小规模部署中，引入 Kafka + Redis + Etcd + MySQL 会造成严重的运维复杂度。PostgreSQL 16+ 足以同时高质量承担：
1. **关系型元数据与审计日志**（Projects、Pipelines、Runs、Approvals、Webhook Deliveries 幂等表）。
2. **事务性任务队列**：利用 `SELECT ... FOR UPDATE SKIP LOCKED` 实现无锁竞争的任务抢占，搭配 `LISTEN/NOTIFY` 实现毫秒级唤醒，彻底消除“写库成功但发 MQ 失败”的双写不一致问题。
3. **心跳租约与故障自愈（Lease Recovery）**：Worker 认领任务后持有一个短租约（如 `lease_expires_at = now() + 30s`），每 10s 心跳续租；若 Worker OOM 或宿主机宕机，控制面巡检协程自动回收过期任务并安全重调度（幂等重试）。
4. **Temporal 存储复用**：开启 Phase 3 引入 Temporal 时，可直接复用同一套 PostgreSQL 集群作为 Temporal Persistence Store，大幅降低单集群内存与运维开销。

### 2.2 缓存亲和性调度器（Cache-Affinity Scheduler）

Dagger 的核心性能优势来自 BuildKit 本地的 Content-Addressed Storage（CAS）。在多 Worker 场景下，随机调度会导致缓存碎片化、命中率骤降。

DagForge 在 PostgreSQL 中维护两张核心调度状态表：
* `workers(id, status, cpu_slots, used_slots, disk_usage_pct, last_heartbeat_at)`
* `worker_cache_affinity(worker_id, repo_id, branch, dagger_module_hash, last_used_at, hit_rate_ema)`

**调度打分策略：**
当一个新 Job 进入 `queued` 状态时，调度器筛选健康且未满载（`used_slots < cpu_slots` 且 `disk_usage_pct < 85%`）的候选 Worker，按加权分数择优派发：

$$\text{Score}(w, j) = W_1 \cdot \text{Match}(w, \text{repo}, \text{branch}) + W_2 \cdot \text{Freshness}(w, j) + W_3 \cdot \text{FreeSlotRatio}(w) - W_4 \cdot \text{DiskPressure}(w)$$

* **冷节点兜底**：当亲和节点繁忙或新扩容节点无本地缓存时，Dagger Engine 自动从 **Harbor Registry Remote Cache** 拉取历史构建层缓存，避免完全冷启动。
* **磁盘防爆保护**：Worker Agent 定期监控 BuildKit 缓存卷水位，触发 BuildKit LRU GC（`keepStorage` 策略），并在磁盘高于阈值时主动向控制面降权。

---

## 3. 原生 OpenTelemetry DAG 可观测性（Mini Dagger Cloud）

Dagger Engine 在执行 LLB/DAG 时原生对外发射符合 OpenTelemetry 规范的 Traces 与 Logs，每个 BuildKit Vertex 对应一个 Span，并携带关键属性（如节点名称、父子 DAG 边关系、耗时、标准输出流以及 `cached` 命中标记）。

**数据链路：**
```text
Dagger Engine (Worker)
  │  OTEL_EXPORTER_OTLP_ENDPOINT=grpc://control-plane:4317
  ▼
Control Plane Embedded OTLP Receiver
  ├──▶ 写入 PostgreSQL (run_spans 分区表 + JSONB 属性索引)
  ├──▶ 实时广播至 SSE Hub (按 run_id 订阅)
  └──▶ 汇总统计单次 Run 的 cache_hit_ratio / critical_path_ms
```

前端订阅 SSE 后即可实时渲染 **DAG 执行瀑布流（Waterfall）**：
* 直观区分**并发执行分支**（如 Go 网关、Python/Rust Worker、React 前端三条线并行推进）；
* 高亮绿色 `CACHED` 徽章，一眼看出 Monorepo 修改局部代码后跳过哪些构建节点；
* 点击任意 Span 节点即可展开对应的隔离日志流，避免传统 CI 并发日志交错乱序的问题。

---

## 4. 安全隔离与凭据管理模型

CI/CD 平台天然执行不受信任的代码，DagForge 从三层做防泄漏隔离：

1. **存储层信封加密**：租户 Secret 使用 AES-256-GCM 加密后存入 PostgreSQL，密钥与密文分离管理。
2. **执行层零落盘 / 防缓存污染**：Worker 获取解密后的 Secret 后，**严禁拼接到命令行参数或明文环境变量**，必须通过 Dagger SDK 的 `dag.SetSecret(name, plaintext)` 构造强类型 `Secret` 对象传入。BuildKit 引擎底层保证：
   * Secret 内容不参与缓存哈希键计算，绝不固化到镜像层或本地 CAS 缓存中；
   * 在 OTel Trace、stdout/stderr 日志中自动脱敏替换。
3. **Fork PR 权限隔离**：来自外部 Fork 仓库的 Pull Request 默认运行在受限沙箱模式，不注入生产部署与 Harbor 推送凭据，仅允许执行单元测试与静态检查。

---

## 5. 复杂发布编排：Temporal + ArgoCD + Gateway API 协作模型

对于无状态的纯 CI（PR 检查），直接走 **PG 队列 → Dagger Worker** 即可，延迟最低；
对于涉及生产变更的 **CD 发布流**，引入 **Temporal** 编排长周期状态机，并与集群现有的 **ArgoCD + Traefik Gateway API + Prometheus + DevLake** 协同：

```mermaid
sequenceDiagram
    participant Git as Git Repo
    participant DF as DagForge Control Plane
    participant TMP as Temporal Workflow
    participant W as Dagger Worker
    participant H as Harbor + SonarQube
    participant Argo as Argo CD (GitOps)
    participant Prom as Prometheus / Gateway API

    Git->>DF: Push to main
    DF->>TMP: Start ReleaseWorkflow(commitSHA)
    TMP->>W: Activity: DaggerCI (Build + Test + SBOM + Trivy + Cosign)
    W->>H: Push Signed Image & Sonar Report
    H-->>TMP: Quality Gate & CVE Summary

    alt 发现 High CVE 或存在 DB Migration
        TMP->>DF: 挂起等待安全/DBA 审批
        Note over TMP: Durable Wait (服务重启不丢状态)
        DF->>TMP: Send Signal(ApprovalGranted)
    end

    TMP->>Argo: Activity: 更新 GitOps (DB Expand Job + Canary 10%) & Wait Sync
    TMP->>TMP: Durable Timer (观察 3 分钟)
    TMP->>Prom: Activity: 轮询 5xx 错误率 & P99 延迟

    alt 指标健康 (5xx < 1% 且 P99 < 200ms)
        TMP->>Argo: 推进 Canary 50% → 观察 → 100% 全量
        TMP->>DF: 通知成功并推送部署事件至 DevLake
    else 指标异常 (触发 Saga 自动回滚)
        TMP->>Argo: 补偿 Activity: 权重切回 0% + 回滚 GitOps Commit
        TMP->>W: 抓取异常 Pod 日志快照归档至 PG
        TMP->>DF: 标红告警并上报变更失败至 DevLake
    end
```

### 全链路优雅取消（Graceful Cancellation）
当用户在 Web UI 点击 **Cancel**，或新提交覆盖旧 PR 构建（Auto-Cancel Stale Runs）时：
`UI Cancel → Control Plane → Temporal CancelWorkflow / PG Status=Cancelling → Worker 取消 Context → 终止底层 BuildKit Session 并释放容器资源`，杜绝僵尸任务与孤儿容器泄漏。

---

## 6. 现有 k3s 集群（`lopollo`）落地与资源规划

DagForge 面向单机或中小规模 k3s 集群优化，资源占用极度克制：
* **下线替代**：移除 `cicd/jenkins-0`（释放 ~920Mi 内存），消除 Groovy/插件维护负担。
* **常驻 Dagger Engine**：以 `StatefulSet` 部署于 `cicd` 命名空间，挂载本地高性能 PVC（50~100Gi）作为持久化 BuildKit CAS 缓存卷。
* **灰度能力零额外组件**：直接复用集群已安装的 **Gateway API CRD (`v1.7`) + Traefik (`v3.7`)**，通过修改 `HTTPRoute` 的 `backendRefs[].weight` 实现精准百分比流量切分，无需引入沉重的 Istio Service Mesh。
* **效能闭环**：将构建耗时、部署频率、变更失败率、自动回滚耗时（MTTR）通过 Webhook 实时推送至现有 **Apache DevLake**，在 Grafana 形成统一工程效能大盘。
