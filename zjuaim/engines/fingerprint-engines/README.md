# 渠道指纹检测的服务器侧引擎

AxonHub `zjuaim.channel-fingerprint` 插件本身只是**连接器**：插件页做本地快检并编排探针，
Dubias 数字指纹与 Veridrop 协议检测由这里的两个独立服务执行，插件把请求发到配置的地址
（`dubiasURL` / `veridropURL`）。引擎不可用时本地快检照常，报告里标注该段不可用。

| 服务 | 上游 | 许可证 | 我们的部分 |
| --- | --- | --- | --- |
| `fp-dubias`（:4700） | [Ikaleio/dubias](https://github.com/Ikaleio/dubias) `lmfpd-sdk@0.3.0` | MIT | `server.mjs` sidecar + Dockerfile + 参考库 pin |
| `fp-veridrop`（:4701） | [mintpopai/mintpop-veridrop](https://github.com/mintpopai/mintpop-veridrop) | **AGPL-3.0** | Dockerfile（源码按 pin 提交构建时取） |

上游两个项目都**没有现成镜像、也没有 Dockerfile**，所以我们自己维护这份薄封装；上游源码与数据
在构建时按下面的 pin 取，仓库里不存大文件。

## 构建与部署

镜像由 `.github/workflows/build-engines.yml` 构建并推到 GHCR，部署就是拉取：

```bash
docker compose pull && docker compose up -d     # 生产：aiapi.zjuaim.com/fp-dubias 与 /fp-veridrop
```

本地构建（需要能访问 GitHub 与 npm/pypi 镜像；构建配方单独放在 `docker-compose.build.yml`，
这样普通的 `docker compose up -d` 在拉不到镜像时**不会**退化成构建）：

```bash
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build
```

## Pin（保证与线上基准一致）

| 内容 | Pin | 校验 |
| --- | --- | --- |
| Dubias 参考库 | 上游提交 `320d03d900013e54df2d39190b19905805935c03` | 构建时校验收到的 `unified_bank.json` = `866ae735…`、`shared_detector.bin` = `a209ffa4…`（与本部署基线一致；上游后续更新不会改变基准） |
| Dubias SDK | npm `lmfpd-sdk@0.3.0` | 版本精确锁定 |
| Veridrop | 上游提交 `dca32815b7edd02bb347dfea51c35218fd88f604`（该仓库自 2026-06 起无新提交） | 构建时 `git checkout --detach` |

升级基准（想跟上游新参考库）就改 `dubias/Dockerfile` 里的 `DUBIAS_REF` 与两个 sha256，然后重建镜像。

## 许可

- Dubias：MIT；参考库与 SDK 说明见仓库 `NOTICE.md`。
- Veridrop：**AGPL-3.0**。对外提供服务时按许可证需要能提供对应源码——即上游的 pin 提交
  （`dca32815…`）加上本目录的 Dockerfile；`NOTICE.md` 里也记了这一条。
