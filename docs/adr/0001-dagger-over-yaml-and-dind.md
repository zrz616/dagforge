# ADR-0001: 选择 Dagger（BuildKit DAG）而非自研 YAML DSL 或 Docker-in-Docker

- **状态**：已采纳（Accepted）
- **日期**：2026-12-29

## 背景（Context）

构建自研 CI/CD 平台时，执行层通常有三种常见方案：
1. **自研 YAML DSL + 宿主机 Shell / Docker Runner**（类似简化版 GitLab Runner / Woodpecker）；
2. **Docker-in-Docker (DinD) 或 Pod-per-Step**（类似 Jenkins Kubernetes Agent / Tekton）；
3. **基于 Dagger（底层 BuildKit LLB/DAG 引擎）的代码化流水线**。

## 决策（Decision）

选择 **Dagger** 作为唯一构建执行引擎，不再设计新的专有 YAML 流水线语法。业务仓库直接维护标准的 Dagger Module（支持 Go / TypeScript / Python），DagForge 控制面通过 Dagger Introspection 发现并调度执行。

## 理由与权衡（Rationale & Trade-offs）

### 为什么放弃 YAML DSL？
* **不可测试、难复用**：YAML 一旦超过 200 行，条件分支、矩阵构建与参数透传会退化为脆弱的字符串模板。
* **本地无法复现**：开发者必须反复 `git commit && git push` 才能调试流水线，反馈循环长达数分钟。

### 为什么放弃裸 DinD / Pod-per-Step？
* **缓存粒度粗且易割裂**：DinD 往往缺乏跨运行时的细粒度层缓存共享；K8s Pod-per-Step 每次启动新 Pod 存在调度冷启动延迟，且步骤间传递产物需要频繁挂载 PVC 或上传下载对象存储。
* **无隐式并行**：需要人工维护静态依赖图，稍有疏忽即出现串行瓶颈或竞态。

### Dagger（BuildKit）带来的结构性优势
1. **Local / CI Parity**：同一份代码在开发者笔记本和 DagForge Worker 上执行行为完全一致，支持失败后“一键复制命令本地复现”。
2. **内容寻址缓存（CAS）与隐式 DAG 并行**：BuildKit 将每个构建步骤抽象为不可变 DAG 节点，根据输入内容哈希精确复用缓存，并自动并发执行无依赖分支。
3. **原生服务容器（`Service`）**：集成测试所需的临时 PostgreSQL/Redis 在 DAG 内部按需拉起、健康检查并沙箱隔离，多条流水线同机并发零端口冲突。
4. **原生 OpenTelemetry 埋点**：无需自研日志解析正则，直接获得每个 DAG 节点的耗时、父子关系与缓存命中状态。
5. **强类型 `Secret` 安全边界**：防止凭据泄漏进 BuildKit 缓存层与日志流。

## 代价与缓解措施（Consequences & Mitigations）

* **代价 1**：BuildKit 本地缓存会持续占用磁盘空间。
  * **缓解**：在 Worker Agent 集成磁盘水位监控，配置 BuildKit GC（`keepStorage` LRU 淘汰），调度器主动避开高磁盘水位节点。
* **代价 2**：Dagger Engine 启动需要容器特权或 rootless BuildKit 配置，且要求业务仓库引入 `dagger.json`。
  * **缓解**：提供标准化、开箱即用的跨语言 Dagger Module 模板库，并以常驻 StatefulSet 形态运行 Dagger Engine 消除冷启动开销。
