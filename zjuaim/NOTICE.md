# 第三方组件与许可证

本仓库分发或引用了以下第三方内容。修改或再分发时请保留对应许可证文件。

| 内容 | 来源 | 许可证 | 位置 |
| --- | --- | --- | --- |
| AxonHub（基线） | [looplj/axonhub](https://github.com/looplj/axonhub)，`v1.0.0-rc.6` | Apache-2.0（根 `LICENSE`） | 仓库根即上游源码 + 我们的定制提交 |
| Dubias 参考库与 SDK 说明 | [Ikaleio/dubias](https://github.com/Ikaleio/dubias)，`lmfpd-sdk@0.3.0` | MIT | 旧仓库 `axonhub-patch` 的 `engines/fingerprint-engines/dubias/data/`（`unified_bank.json`、`shared_detector.bin`，~32 MB，离线内嵌） |
| Veridrop（自托管） | [mintpopai/mintpop-veridrop](https://github.com/mintpopai/mintpop-veridrop)，main，2026-12-17 抓取，未修改 | **AGPL-3.0** | 旧仓库 `axonhub-patch` 的 `engines/fingerprint-engines/veridrop/` |
| 分词器参考词表（tokenizer.json） | HuggingFace 各官方仓库 | 各模型自有许可 | **不在仓库中**；由 `zjuaim/plugins/channel-fingerprint/dataset/fetch_tokenizers.py` 按需下载 |
| 渠道指纹检测插件 | ZJUAIM 自有代码 | 内部代码（本仓库管理员所有） | `zjuaim/plugins/channel-fingerprint/` |
| 生图助手插件 | ZJUAIM 自有代码 | 内部代码（本仓库管理员所有） | `zjuaim/plugins/image-agent/` |

说明：

- Veridrop 为 AGPL-3.0。旧仓库按其许可证原样分发上游代码；若你在修改后将其作为网络服务对外
  提供，AGPL 要求向使用者提供对应源码（保留该目录与上游 LICENSE 即可满足）。
- 仓库不包含任何 API Key、数据库口令或用户数据；插件与引擎只在内存中处理上游密钥。
