# PulseGate — 云原生复杂发布靶子项目（Demo App）

`PulseGate` 是内置于 DagForge Monorepo 的云原生示范应用，遵循 **“业务逻辑轻量化，发布链路企业化”** 的设计原则：用精简的代码量构造一个天然具备多语言构建、契约耦合、状态存储迁移、供应链安全与高风险流量入口特征的云原生系统，用于全方位验证与演示 DagForge 的 CI/CD 能力。

---

## 1. 业务定位与 Monorepo 模块

**定位**：多租户 API / AI 流量网关与异步计费平台。

```text
examples/pulsegate/
├── proto/                 # Protobuf 共享契约（gateway 与 billing-worker 共用）
├── services/
│   ├── gateway/           # [Go] 核心数据面网关：鉴权、Redis 限流、流量转发、Prometheus /metrics、可控故障注入开关
│   └── billing-worker/    # [Python / Rust] 消费 Redis Stream 异步计费与异常用量检测，写入 PostgreSQL
├── web/                   # [React / Next.js + TS] 租户控制台（API Key、配额与监控视图）
├── migrations/            # PostgreSQL 数据库迁移 SQL（Expand-Contract 模式）
├── deploy/                # Helm Chart & Gateway API HTTPRoute (支持权重灰度)
├── tests/                 # k6 压测脚本与端到端冒烟测试
└── .dagger/               # 零 YAML 的 Dagger 构建与验证流水线
```

---

## 2. 为什么它的发布流程天然复杂？

1. **核心流量入口**：不能停机发布或一刀切全量，必须通过 Gateway API `HTTPRoute` 执行 **10% → 50% → 100% Canary 灰度**，并结合 Prometheus 实时校验 5xx 与 P99 延迟。
2. **多语言与契约强耦合**：修改 `proto/` 会影响 Go 与 Python/Rust 双端，必须执行 `buf breaking` 破坏性变更检测；而仅修改 `web/` 时，后端与 Protobuf 构建节点应通过 Dagger BuildKit CAS 100% 命中缓存跳过。
3. **账单落库强一致**：涉及 PostgreSQL 表结构变更时，必须先做向前兼容性演练（Expand-Contract），防止新旧版本双跑期间打崩旧版 Pod。
4. **可演练的自动化回滚**：在 `gateway` 中预留可控故障注入变量（如 `INJECT_5XX_RATE=0.2`），用于现场演示 **Canary 10% 阶段自动触发 Prometheus 告警 → Temporal Saga 瞬时切流回滚**。

---

## 3. 端到端发布流水线分工

| 阶段 | 执行引擎 | 核心步骤 |
| :--- | :--- | :--- |
| **1. 高并发 CI** | **Dagger (BuildKit DAG)** | `buf breaking` 契约检查 → Go / Worker / React 隐式并行构建 → Dagger `Service` 拉起隔离 PG+Redis 跑集成测试 → SonarQube 扫描 |
| **2. 供应链安全** | **Dagger** | 多架构 OCI 镜像构建 → Syft 生成 SBOM → Trivy 漏洞扫描 → Cosign 签名 → 推送至 Harbor |
| **3. PR 预览环境** | **Temporal + ArgoCD** | 为每个 PR 创建独立命名空间并回复预览地址；Temporal Timer 24h 到期或 PR 关闭自动清理 |
| **4. 生产准入** | **Temporal Signal** | 校验发布窗口；若存在 `High` CVE 或 `migrations/` 变更，自动挂起等待安全/DBA 审批 |
| **5. 渐进灰度与回滚** | **Temporal + ArgoCD + Gateway API** | 执行 DB Expand 迁移 Job → 10% 灰度（k6 流量 + Prometheus 巡检 3m）→ 50% → 100%；任一阶段指标越界即触发 Saga 秒级回滚并归档现场日志 |
