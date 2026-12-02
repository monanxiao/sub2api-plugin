# gpt工具包 v0.3.12

提供智商检测、账号自动登录授权和本地 2FA 验证码工具。

联系作者QQ：2182133474

- 检测账号列表支持分页、单个检测和全部检测。仅当前状态正常且检测模型已确认可用的账号可检测。
- 自动登录按平台账号列表和账号库匹配，支持绑定代理、邮箱密码和 TOTP。
- 2FA 页面已精简说明，密钥输入框内置眼睛图标，复制结果显示在按钮下方。
- 检测操作按钮靠左显示，账号授权功能入口命名为「掉线巡检」。
- 表单标签与输入框统一左右排列，2FA 输入提示改为「请输入2FA」。
- 移除各侧边菜单页面重复的标题和说明，直接展示操作控件与数据。

## 下载与安装

本版本安装包已完成签名。直接复制以下完整签名公钥配置到宿主实际生效的 `config.yaml`：

```yaml
plugins:
  allow_unsigned: false
  trusted_publishers:
    iqguard-619b7b1a4fdd: "JnUA2jso0owIjl3GCPF+6DYjRZGs0nzNeCQiPvTlYVY="
```

Docker 容器内默认路径为 `/app/data/config.yaml`；若 Compose 挂载 `./data:/app/data`，修改宿主机的 `./data/config.yaml`。已有 `plugins` 或 `trusted_publishers` 时合并上述字段，保留其他配置。

保存后，在 Compose 目录执行：

```bash
docker compose restart sub2api
```

1. 下载附件 `iq-guard-0.3.12.s2plugin`。
2. 首次安装前按上方配置公钥并重启宿主；已信任原智商检测发布者的宿主沿用原公钥。
3. 在 sub2api「插件管理」上传安装包，启用插件及绑定，再到顶部「配置」填写共用管理地址和密钥。

`CHECKSUMS.sha256` 提供安装包与公钥配置的 SHA-256 校验值。GitHub 自动生成的 Source code 压缩包用于查看源码；后台上传请选择 `.s2plugin` 附件。

## 二次开发

二次开发需要具备 Go、Node.js / npm、前端开发及 Linux / Docker 的相关基础，能够自行修改代码和调试排错。普通使用按上述步骤安装我们已签名发布的版本即可。

插件 ID：`local.iq-guard`。支持 Linux amd64 / arm64，宿主版本范围 `>=0.2.26 <0.3.0`。

已通过本地安装器与界面回归；实际 OpenAI 账号及 Alpine Docker 宿主联调待验证。
