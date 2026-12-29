# ADR-0003: 精准替代 Jenkins，并与 ArgoCD / Harbor / SonarQube / DevLake 协作

- **状态**：已采纳（Accepted）
- **日期**：2026-12-29

## 背景（Context）

目标部署环境（k3s 集群）已运行一整套典型云原生 DevOps 基础设施：
* **CI**：Jenkins（高内存占用、插件维护繁重、难以本地复现）
* **GitOps CD**：Argo CD
* **制品库与扫描**：Harbor（内置 Trivy）
* **代码质量治理**：SonarQube
* **效能度量**：Apache DevLake + Grafana
* **流量入口**：Traefik v3 + Kubernetes Gateway API CRD

需要决策：DagForge 应当彻底替代整套工具链，还是定位于其中某一环？

## 决策（Decision）

**只彻底替代 `Jenkins`，不重复造轮子去替代 `ArgoCD`、`Harbor`、`SonarQube` 和 `DevLake`，而是以 DagForge 作为核心构建与发布编排中枢，与它们形成松耦合的云原生协同架构。**

## 逐组件边界与理由

1. **替代 `Jenkins`**：Jenkins 是整条链路的维护瓶颈与性能短板。替换为 DagForge 后，可消除 Groovy/插件地狱、获得指令级 BuildKit 缓存与 OTel 可视化，并释放约 ~1Gi 集群内存。
2. **保留并协作 `Argo CD`**：
   * DagForge（+ Temporal）擅长**流程驱动的命令式编排（Imperative Workflow）**：何时构建、何时审批、何时调整灰度权重、何时触发回滚。
   * Argo CD 擅长**声明式 GitOps 终态收敛（Declarative Reconciliation & Drift Detection）**：持续确保集群实际状态与 Git 仓库一致。
   * 二者协作模式：DagForge 在审批与验证通过后提交 GitOps 变更并等待 Argo CD Sync Healthy，兼顾流程灵活性与 GitOps 审计合规性。
3. **集成 `Harbor + Trivy`**：Harbor 既作为 OCI 镜像仓库，也作为 BuildKit Remote Cache 后端解决冷节点缓存问题；与 Dagger 内嵌 Trivy 构成“推送前左移扫描 + 入库后持续扫描”双保险。
4. **集成 `SonarQube`**：在 Dagger DAG 中以独立并行节点执行 `sonar-scanner`，并通过 SonarQube Quality Gate API 决定是否放行发布，保留其长期技术债趋势追踪能力。
5. **对接 `Apache DevLake`**：通过 DevLake Webhook 上报 DagForge 的构建、部署与回滚事件，打通 DORA 四大核心指标（部署频率、变更前置时间、变更失败率、MTTR），形成完整的平台工程闭环。
6. **复用 `Traefik + Gateway API`**：直接利用集群已有的标准 `HTTPRoute` 权重分流实现 Canary 灰度，避免引入高开销的 Service Mesh（如 Istio）。

## 影响（Consequences）

* **正向影响**：架构贴近真实大厂平台工程（Platform Engineering）实践；改造风险可控，可直接以现有业务应用进行 **Jenkins vs DagForge** 同集群定量基准对比。
* **注意项**：需为 Harbor、SonarQube、ArgoCD、DevLake 抽象清晰的 Adapter / Connector 接口，确保在缺少上述外部组件的纯本地 Docker Compose 环境下，DagForge 依然可降级独立运行。
