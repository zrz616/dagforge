# DagForge Platform Core

本目录存放 **DagForge CI/CD 控制面与 Worker 执行节点** 的核心实现代码。

## 当前已落地的 Phase 1 骨架结构

```text
platform/
├── cmd/
│   ├── control-plane/          # HTTP API、Webhook 入口、PG 租约回收协程、优雅退出
│   └── worker-agent/           # Worker 心跳注册、SKIP LOCKED 抢占、租约续租与取消传播
├── internal/
│   ├── api/                    # Go 1.22 REST API (projects / runs / cancel / github webhook)
│   ├── domain/                 # 核心领域模型 + 一键本地复现命令生成器
│   ├── executor/               # DaggerRunner（连接常驻 DAGGER_RUNNER_HOST，转发 OTLP，安全注入 Secret）
│   ├── orchestrator/           # Orchestrator 接口抽象（Phase 1 Pure-PG；Phase 3 可插拔 Temporal）
│   ├── scheduler/              # BuildKit 缓存亲和性加权打分调度算法
│   ├── secrets/                # AES-256-GCM 认证加密（含 AAD 绑定）
│   ├── store/                  # PostgreSQL 16+ 存储、SKIP LOCKED 队列、租约自愈与亲和索引
│   └── webhook/                # GitHub HMAC-SHA256 验签、push/PR 解析与 Fork PR 识别
├── migrations/
│   ├── 000001_init_control_plane.up.sql
│   └── 000001_init_control_plane.down.sql
├── deploy/
│   ├── docker-compose.yml      # 本地 PG + Dagger Engine（支持 --profile temporal）
│   └── k3s/dagger-engine/      # 面向 k3s cicd 命名空间的常驻 Dagger Engine StatefulSet + 50Gi PVC
└── Makefile
```

## 快速验证

```bash
# 运行单元测试（含竞态检测）与编译
make test
make build

# 启动本地 PostgreSQL + 常驻 Dagger Engine
make dev-up

# 校验 k3s 常驻 Dagger Engine 清单（不改动线上集群）
make k3s-dagger-dry-run
```
