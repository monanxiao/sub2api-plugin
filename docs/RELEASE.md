# 签名与版本使用说明

本项目发布的 `.s2plugin` 安装包已由维护者签名。签名私钥由维护者保管，安装时只需使用同一版本提供的 `publisher-config.yaml` 发布者公钥配置。

## 安装已发布版本

1. 选择所需版本，从附件区下载 `.s2plugin` 和 `publisher-config.yaml`。[版本下载](https://github.com/monanxiao/sub2api-plugin/releases)
2. 首次安装时，将公钥配置合并到宿主实际生效的配置文件，再重启 sub2api。已信任该发布者时，继续使用现有配置即可。[宿主配置步骤](PLUGIN.md#信任签名)
3. 在 sub2api「插件管理」上传 `.s2plugin`，启用插件及其 OpenAI OAuth 出站绑定。[安装与升级说明](MERGED-PLUGIN.md)

维护者负责构建、签名和发布版本。下载安装包即可使用，无需准备开发环境、生成密钥、构建或创建 Git 标签及 Release。需要核对附件时，可使用同一版本提供的 `CHECKSUMS.sha256`。

## 二次开发

自行修改源码需要具备 Go、Node.js、Linux/Docker 宿主配置及故障排查基础。开发前请确认所需工具链和对应版本的宿主环境。
