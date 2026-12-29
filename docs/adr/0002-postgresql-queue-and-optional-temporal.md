# ADR-0002: PostgreSQL 任务队列与 Temporal 持久化编排的职责边界

- **状态**：已采纳（Accepted）
- **日期**：2026-12-29

## 背景（Context）

在架构规划初期面临一个经典问题：**既然已经使用了 PostgreSQL，是否必须引入 Temporal？还是完全用 PostgreSQL 自研状态机？**

强行在 Day 1 引入 Temporal 会导致简单 CI 任务路径过重；但完全不考虑 Temporal，又难以优雅地支撑复杂的长周期 CD 发布流程（人工多方审批、定时发布窗口、灰度观察休眠与异常 Saga 回滚）。

## 决策（Decision）

采用 **“PostgreSQL-First，Temporal 渐进式专职 CD 编排”** 的双层解耦架构：

1. **CI 构建调度层（必选，纯 PostgreSQL）**：
   * 使用 PostgreSQL 实现分布式任务队列（`SELECT ... FOR UPDATE SKIP LOCKED` + `LISTEN/NOTIFY`）与租约心跳回收（Lease Recovery）。
   * 负责 Webhook 幂等去重、缓存亲和性 Worker 选型、OTel Span 与审计日志存储。
2. **CD 发布编排层（Phase 3 可选增强，Temporal）**：
   * 仅将跨阶段、长生命周期的发布流程建模为 Temporal Workflow；单次 Dagger 构建作为 Temporal 的一个 Activity 执行（通过 Activity Heartbeat 汇报进度）。
   * Temporal 持久化存储直接复用同一 PostgreSQL 实例，不引入额外数据库中间件。

## 边界划分对照

| 场景特征 | 推荐归属层 | 原因 |
| :--- | :--- | :--- |
| PR 触发构建、单测、扫描（秒~分钟级） | **PostgreSQL 队列 + Dagger** | 路径短、低延迟、无需事件溯源重放开销 |
| 跨多 Worker 的缓存亲和打分调度 | **PostgreSQL 控制面** | 需要强一致查询 Worker 实时水位与亲和索引 |
| 等待安全/DBA 人工审批（小时~天级） | **Temporal Signal** | 零轮询开销，控制面重启后自动从断点恢复 |
| PR 临时预览环境 24h 自动回收 | **Temporal Timer** | 持久化定时器，支持提前收到 `PR Closed` 取消 |
| 10%→50%→100% 灰度巡检与异常回滚 | **Temporal Workflow + Saga** | 代码化表达补偿逻辑，天然防止半途崩溃导致集群处于中间脏状态 |

## 代价与缓解措施

* **代价**：引入 Temporal 后需要维护 Workflow 确定性（Determinism）与版本兼容策略，增加一定学习与内存开销（~400-500Mi）。
* **缓解**：在平台内部抽象统一的 `Orchestrator` 接口，使轻量部署模式可以关闭 Temporal 仅运行 `Dagger + PG`（Pure CI Mode），完整模式开启 `Dagger + PG + Temporal`（Full CI/CD Mode）。
