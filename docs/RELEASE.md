# 签名与版本使用说明

当前本地打包版本为 `0.3.20`。仓库 `releases/` 目录提供 [签名安装包](../releases/iq-guard-0.3.20.s2plugin)、[发布者公钥配置](../releases/publisher-config.yaml) 和 [SHA-256 校验清单](../releases/CHECKSUMS.sha256)。本次打包尚未向 GitHub 发布或升级宿主。

gpt工具包的 `.s2plugin` 安装包已签名。首次安装时，将以下发布者公钥配置复制到 sub2api 宿主实际生效的 `config.yaml`。Docker 容器默认路径是 `/app/data/config.yaml`。

```yaml
plugins:
  allow_unsigned: false
  trusted_publishers:
    iqguard-619b7b1a4fdd: "JnUA2jso0owIjl3GCPF+6DYjRZGs0nzNeCQiPvTlYVY="
```

已有 `plugins` 时，将上面的字段合并到现有配置，保留其他受信任的发布者。保存配置并重启 sub2api。已经信任该发布者的宿主可沿用现有配置。版本附件 `publisher-config.yaml` 也提供同一份公钥配置。

## 安装插件

1. 获取 [iq-guard-0.3.20.s2plugin](../releases/iq-guard-0.3.20.s2plugin)。已发布版本也可从 [GitHub 版本页](https://github.com/monanxiao/sub2api-plugin/releases) 获取，安装前核对文件版本。
2. 配置公钥并重启后，在 sub2api「插件管理」上传 `.s2plugin`，启用插件及其 OpenAI OAuth 出站绑定。[安装与升级说明](MERGED-PLUGIN.md)

构建、签名和版本发布由维护者完成。如需核对下载文件，可使用同版本的 `CHECKSUMS.sha256`。[v0.3.20 验证记录](VERIFICATION-plugin-v0.3.20.md) 列出了安装包大小、SHA-256 和验证范围。

## 二次开发

自行修改源码需要具备 Go、Node.js、Linux/Docker 宿主配置及故障排查基础。开发前请确认所需工具链和对应版本的宿主环境。
