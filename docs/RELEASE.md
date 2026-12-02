# GitHub 版本发布

用户在 [Releases](https://github.com/monanxiao/sub2api-plugin/releases) 中选择版本，下载 `.s2plugin` 附件。README 提供最新版本入口和当前安装包直链。

## 准备安装包

发布文件统一放在项目的 `发布/` 文件夹：

- `iq-guard-VERSION.s2plugin`：后台上传安装包。
- `publisher-config.yaml`：发布者公钥配置。
- `CHECKSUMS.sha256`：两个附件的校验清单。
- `RELEASE_NOTES.md`：该版本的说明。

签名密钥保留在本地 `.private/`，不提交到 Git，也不上传 Release。

发布附件按原始字节提交，避免不同系统的换行转换导致校验值变化。根目录的 `publisher-config.yaml` 是构建使用的公钥配置源，构建时复制到发布目录。

先更新插件版本及发布说明，再使用原签名密钥构建：

```powershell
./build.ps1 -SigningKey ./.private/iqguard.ed25519
```

## 发布版本

提交本次源码、发布文件和说明，创建与插件清单一致的版本标签后推送：

```powershell
git add .
git commit -m "Release v0.3.12"
git push origin main
git tag -a v0.3.12 -m "gpt工具包 v0.3.12"
git push origin v0.3.12
```

`.github/workflows/release.yml` 在收到 `v*` 标签时校验安装包，并将三个下载附件上传到同名 GitHub Release。上传完成后发布，用户即可在版本页点击下载。

发布失败时先查看仓库 Actions 的 `Publish plugin release` 运行记录；修复原因后重新运行失败任务。如果失败时已经生成未发布的草稿，先在 Releases 中确认并删除该草稿，再重跑。工作流不覆盖已有 Release；已发布的版本保持不变，后续修改使用新版本号。
