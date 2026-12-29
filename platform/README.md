# DagForge Platform Core

本目录存放 **DagForge CI/CD 控制面与 Worker 执行节点** 的核心实现代码（Phase 1 起逐步落地）。

## 规划模块结构

```text
platform/
├── cmd/
│   ├── control-plane/    # HTTP/gRPC API, Webhook, OTLP Receiver, SSE Hub, Scheduler
│   └── worker-agent/     # 认领 PG 队列 / Temporal Activity，驱动常驻 Dagger Engine
├── internal/
│   ├── webhook/          # GitHub/GitLab HMAC 验签与 delivery_id 幂等处理
│   ├── scheduler/        # PostgreSQL SKIP LOCKED 队列、租约回收与缓存亲和性打分
│   ├── otel/             # Embedded OTLP gRPC Collector 与 DAG Span 聚合
│   ├── secrets/          # AES-256-GCM 信封加密与 Dagger Secret 注入桥接
│   ├── orchestrator/     # 抽象编排接口（Pure PG 模式 / Temporal Durable CD 模式）
│   └── connectors/       # Harbor / SonarQube / ArgoCD / DevLake 适配器
├── migrations/           # PostgreSQL 控制面 DDL 迁移脚本
├── web/                  # React / Next.js DAG 瀑布流、动态触发与审批台 UI
└── deploy/               # Docker Compose 本地环境 & k3s Helm Chart
```
