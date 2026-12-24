# 部署（AxonHub + 检测引擎）

本目录是生产实例的部署文件（已脱敏）。目标命名：AxonHub 容器 `axonhub` + `postgresql-axonhub`
+ `redis-axonhub`，经由 traefik 对外。

## 前置

- docker + docker compose 插件；
- （推荐）traefik 反代，docker external 网络名为 `web`；不用 traefik 的话见下文替代方案；
- 已按 `zjuaim/README.md` 构建好 AxonHub 镜像（`zjuaim/build/build-image.sh` 或 CI 推送的 GHCR 镜像）。

## 步骤

```bash
cp .env.example .env
vi .env                  # AXONHUB_DB_PASSWORD=<强口令>
vi docker-compose.yml    # 把 traefik 标签里的 aiapi.zjuaim.com 换成你的域名
docker compose up -d
curl -s http://127.0.0.1:8090/health
```

首次启动自动建库并执行迁移；rc.5 以前的数据库升级到 rc.6 无需数据迁移
（启动日志会出现 `skipping migration`，属正常）。

## 不用 traefik 的替代

把 `axonhub` 服务的 `labels`（traefik 部分）替换为端口映射即可：

```yaml
    ports:
      - "8090:8090"
```

检测引擎同理：引擎目录（生产机 `/home/admin/services/fingerprint-engines/`）的 `docker-compose.yml` 里给两个服务加
`ports: ["4700:4700"]` / `["4701:4701"]`，并把插件配置里的引擎地址改成对应 URL
（如 `http://<实例IP>:4700`）。注意插件网络授权为 `^https://.+$`：走 http 时需要把授权
改成允许你的地址格式。

## 辅助脚本

- `make-admin-token.sh`：从数据库读取 `system_jwt_secret_key` 现场签发 2 小时有效的管理员
  JWT（user_id=1），供管理 API 调试用。**用完即弃，不要保存到文件**。
- `install-plugin.sh`：上传/升级 `zjuaim.channel-fingerprint` 插件并授予
  `read_channels`、`write_channels`、网络 `^https://.+$`。用法：

```bash
TOKEN="$(./make-admin-token.sh)" BASE_URL=https://<你的域名> \
  ./install-plugin.sh ../plugins/channel-fingerprint/dist/zjuaim.channel-fingerprint-0.3.2.axplugin

# 生图助手（需要本仓库源码构建的镜像：响应钩子、宿主生图、/media 路由与改图）
BASE_URL=https://<你的域名> TOKEN="$TOKEN" PLUGIN_ID=zjuaim.image-agent \
  GRANTED_PERMISSIONS='images,read_data_storages' GRANTED_NETWORK='' \
  ./install-plugin.sh ../plugins/image-agent/dist/zjuaim.image-agent-0.3.0.axplugin
```

- `set-agents.sh`：给 `zjuaim.image-agent` 绑定整套生图 agent（`agent.<生图模型名>`），
  可重复执行（等同更新）。先装好插件再跑：

```bash
TOKEN="$(./make-admin-token.sh)" BASE_URL=https://<你的域名> ./set-agents.sh
# 覆盖默认：CHAT_MODEL=gpt-6.2-sol STORAGE_ID=2 MODELS="nano-banana-3 gemini-3-pro-image"
# 脚本还会维护一个专用虚拟渠道来发布这些模型名（控制台下拉框只列启用渠道的模型），
# 不要把它们写到业务渠道上；虚拟渠道名用 VIRTUAL_CHANNEL_NAME 覆盖。
```

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `AXONHUB_DB_PASSWORD` | Postgres 口令（compose 与 `config.yml` 的 DSN 共用） |

## 配置要点（config.yml）

- `cache.mode: two-level`（进程内存 + Redis），API Key 缓存在 Redis 中 30 分钟过期——
  编辑模板/Key 后最迟约 30 秒在所有实例生效；
- `AXONHUB_SERVER_SSE_KEEP_ALIVE_*`（compose 环境变量）保持 SSE 连接；
- `gc`/`provider_quota` 按需调整。
