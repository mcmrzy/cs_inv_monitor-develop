# CS-INV 光伏逆变器物联网监控系统

CS-INV 用于监控光伏电站、逆变器和储能电池。运维人员可在 Web 管理后台查看多站点数据、处理告警、批量设置参数和管理固件。现场人员可用 Flutter App 配网、查看设备状态，并在支持的机型上通过蓝牙或 Wi-Fi 热点直连设备。

## 快速开始

以下步骤从仓库根目录开始，使用与 [CI](.github/workflows/ci.yml) 相同的[隔离测试环境](deploy/docker-compose.test.yml)。只调试 Web 和后端时，准备好 Docker Compose、Node.js 24 和 npm 即可。仓库用 Git LFS 管理 PNG、JPG 图片，第一次检出后请确认已安装 Git LFS。

### 1. 启动测试服务

```sh
git lfs pull
docker compose -f deploy/docker-compose.test.yml up -d --build --wait --wait-timeout 300
curl -fsS http://127.0.0.1:18888/health
```

网关正常时，响应中包含 `"status":"ok"` 和 `"service":"api-gateway"`。该检查只验证网关进程。要确认业务 API 可访问，可再请求 `GET /api/v1/timezones`。

| 测试服务 | 本机端口 | 用途 |
| --- | --- | --- |
| API 网关 | `18888` | Web 和集成测试的统一入口 |
| 业务 API | `18080` | 单独排查业务服务 |
| PostgreSQL / Redis | `15432` / `16379` | 隔离的测试数据与缓存 |
| EMQX | `11883` | 测试设备的 MQTT 接入 |

### 2. 启动 Web 管理后台

在 PowerShell 中运行以下命令，将 Vite 的 `/api` 请求转发到测试网关。

```powershell
cd inv-admin-frontend
npm ci
$env:VITE_PROXY_TARGET = 'http://127.0.0.1:18888'
npm run dev
```

使用 Bash 时，将设置环境变量的一行换成 `export VITE_PROXY_TARGET=http://127.0.0.1:18888`。打开 [本地管理后台](http://localhost:5173)，使用测试环境的账号登录。已有开发网关监听 `8888` 时，可省略环境变量，[Vite](inv-admin-frontend/vite.config.ts) 默认代理到 `http://localhost:8888`。

### 3. 停止测试环境

按 Ctrl+C 结束 Vite。在仓库根目录执行以下命令，保留测试数据卷。

```sh
docker compose -f deploy/docker-compose.test.yml down
```

### 运行移动端

使用 Flutter 3.44 系列和 Dart 3.12 或兼容版本，依赖约束见 [pubspec.lock](inv_app/pubspec.lock)。连接手机或启动模拟器，在仓库根目录执行以下命令。

```sh
cd inv_app
flutter pub get
flutter devices
flutter run
```

App 的服务地址独立于 Vite。真机上的 `127.0.0.1` 指向手机自身，测试环境的端口默认只绑定开发机回环地址。联调前请确认手机能访问目标测试服务。蓝牙配网、设备热点和本地升级还需要兼容的实机。

## 服务与数据流

| 模块 | 主要职责 | 代码入口 |
| --- | --- | --- |
| API 网关 | JWT 校验、权限检查、限流、请求转发 | [api-gateway](api-gateway/internal/routes/routes.go) |
| 业务 API | 账号与组织、电站、设备、告警、远程控制、升级任务 | [business-api](business-api/cmd/main.go) |
| 设备通信 | 处理 MQTT 消息、解析遥测、处理告警、下发命令和接收回报 | [device-communication](device-communication/cmd/main.go) |
| 消息桥接 | 接收 EMQX Webhook 并将消息转发至 Kafka | [mqtt-kafka-bridge](mqtt-kafka-bridge/main.go) |
| Web 管理后台 | React、TypeScript、Ant Design，提供监控和运维页面 | [inv-admin-frontend](inv-admin-frontend/src/pages/) |
| 移动端 | Flutter，提供电站监控、蓝牙直连、离线模式和 OTA | [inv_app](inv_app/lib/features/) |

- **设备上报**　设备通过 MQTT 将遥测、状态和告警发往 EMQX。设备通信服务按配置接收消息，解析后更新 PostgreSQL / TimescaleDB 和 Redis。启用桥接时，消息还可经 Webhook 写入 Kafka。
- **用户查询**　Web 和 App 通过网关访问 `/api/v1` 下的 REST 接口。服务端存储 UTC 时间，客户端按本地时区展示。对接业务接口的系统可直接使用 REST API。
- **远程设置**　业务 API 校验设备权限和参数，设备通信服务向设备发送命令。收到提交响应后，客户端还需根据设备最新回报核对参数值。
- **固件升级**　云端支持单固件和升级包任务。App 也可按设备能力选择 BLE 或 Wi-Fi 热点进行本地升级。验收时应核对升级结果及重启后设备上报的固件版本。

## 常用设备接口

以下请求需要登录凭据和对应设备权限。将 `{sn}` 替换为设备序列号，并携带 `Authorization: Bearer <token>`。接口定义见[业务路由](business-api/cmd/main.go)。

| 操作 | REST 接口 |
| --- | --- |
| 获取最新遥测 | `GET /api/v1/devices/by-sn/{sn}/realtime` |
| 查询历史数据 | `GET /api/v1/devices/by-sn/{sn}/telemetry` |
| 查看设备支持的控制能力 | `GET /api/v1/devices/by-sn/{sn}/control-capabilities` |
| 提交控制命令 | `POST /api/v1/devices/by-sn/{sn}/control` |
| 读取已上报的配置 | `GET /api/v1/devices/by-sn/{sn}/control-state` |
| 查询命令历史 | `GET /api/v1/devices/by-sn/{sn}/commands/history` |

排查设置未生效时，先检查设备在线状态，再对照命令历史和配置上报时间。若读到的配置早于本次操作，仍需等待设备回报或按机型发起配置查询。旧值无法证明本次写入失败。

## 开发与验证

四个 Go 服务各自维护 `go.mod`，当前声明 Go 1.26.9。以下命令在仓库根目录运行，需要 GNU Make 和兼容的 Shell。各模块实际执行的命令见 [Makefile](Makefile)。

| 目标 | 命令 |
| --- | --- |
| 构建四个 Go 服务、测试业务和设备服务、静态检查四个服务 | `make build-go && make test-go && make vet-go` |
| 对四个 Go 服务运行竞态检测和覆盖率测试 | `make test-unit-go` |
| Web 类型检查、单元测试、构建 | `make type-check && make test-unit-frontend && make build-web` |
| Flutter 静态分析和测试 | `make analyze-app && make test-app` |
| 在测试服务启动后运行集成测试 | `make test-integration` |

要单独调试 Go 服务，可在对应目录准备本地 `config.yaml`，然后从根目录分别执行 `make run-api`、`make run-device` 或 `make run-gateway`。请核对数据库、Redis、消息服务和上游地址，避免开发进程连接生产环境。

### 数据库与部署

- [数据库基线](database/schema.sql) 与[增量迁移](database/migrations/) 共同维护数据库结构。新增变更应追加迁移，保留历史脚本。业务 API 开启自动迁移时，会在启动阶段执行[迁移逻辑](business-api/internal/migration/)。
- `make docker-up` 使用[常规部署配置](deploy/docker-compose.yml)，从 `deploy/.secrets/.env` 读取环境变量。该配置将网关映射到宿主机 `8888`，将管理后台映射到 `3000`。使用前需另行确认 EMQX、Kafka 等服务的连接配置。
- 请勿提交本地密钥、令牌、签名文件或生产环境配置。提交前检查新增源码、迁移和资源文件，排除构建产物与临时目录。

### 常见问题

| 现象 | 排查方法 |
| --- | --- |
| 页面可打开，但 API 返回 502 | 核对 Vite 代理端口，修改 `VITE_PROXY_TARGET` 后重启 Vite。 |
| 测试环境启动超时 | 在根目录运行 `docker compose -f deploy/docker-compose.test.yml ps`，再用 `docker compose -f deploy/docker-compose.test.yml logs --tail=100 inv-api-server` 查看业务服务日志。 |
| 克隆后图片无法显示 | 执行 `git lfs pull`，确认资源已下载，再重新构建客户端。 |

## 协议与参考资料

- [新设备接入指南](docs/device-onboarding-guide.md) · [MQTT 接口](docs/MQTT接口文档.md) · [EMQX 规则示例](docs/emqx_rule_engine_sql.md)
- [BLE 配网](docs/BLE_Provisioning_Protocol.md) · [BLE 本地通信](docs/BLE_Local_Communication_Protocol.md) · [ARM 与 ESP32 串口协议](docs/ARM_ESP32_UART_Protocol.md)
- [设备端 OTA 开发指南](docs/设备端OTA程序开发指南.md) · [渠道平台 API](contracts/openapi/channel-platform-v1.yaml) · [设备调试 API](contracts/openapi/device-debug-v1.yaml)

## 许可证

本项目为私有软件。未经授权不得复制、修改或分发。
