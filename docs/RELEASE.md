# 维护者发布指南

普通安装请从 GitHub Releases 下载 `.s2plugin`，配置发布者公钥后在 sub2api 后台上传。[插件安装说明](MERGED-PLUGIN.md#安装已发布版本)

自行修改、构建或发布插件时，请准备 Go 1.25+、Node.js 22+、npm、tar 和 Git，并具备构建签名、Linux/Docker 宿主配置及故障排查基础。

## 构建发布附件

先更新插件版本和 `发布/RELEASE_NOTES.md`，将 `SIGNING_KEY` 设为签名密钥的路径，再执行相应的构建命令。官方版本使用与根目录 `publisher-config.yaml` 匹配的原签名密钥。自行签名时，使用对应的发布者公钥配置，并让待安装的宿主信任该公钥。

在 Linux 或 macOS 上执行以下命令。

```sh
sh build.sh
```

在 Windows PowerShell 中执行以下命令。

```powershell
./build.ps1
```

构建脚本运行 Go 测试和 vet，打包登录执行器、编译 Linux 运行文件并签名。仅构建时使用 `sh build.sh --build-only` 或 `./build.ps1 -BuildOnly`。

发布文件位于 `发布/` 文件夹。

- `iq-guard-VERSION.s2plugin` 是后台上传的安装包。
- `publisher-config.yaml` 是发布者公钥配置，由构建脚本从根目录复制。
- `CHECKSUMS.sha256` 记录两个下载附件的校验值。
- `RELEASE_NOTES.md` 是版本说明。

发布附件按原始字节提交，避免换行转换改变校验值。签名密钥保存在本地 `.private/`，切勿提交到 Git 或上传到 Release。

## 发布新版本

暂存并检查该版本的源码、发布文件和说明。使用新的版本号，确保标签、清单和安装包版本一致。以下命令从当前清单读取版本号。

```powershell
$version = (Get-Content -Raw -LiteralPath 'manifest.source.json' | ConvertFrom-Json).version
$tag = "v$version"
git diff --cached --stat
git commit -m "Release $tag"
git push origin main
git tag -a $tag -m "gpt工具包 $tag"
git push origin $tag
```

推送 `v*` 标签后，`.github/workflows/release.yml` 校验签名和附件，再上传到同名的 GitHub Release 草稿。附件齐全后，工作流发布该版本。

遇到发布失败，请查看仓库 Actions 的 `Publish plugin release` 运行记录。修复原因后重新运行失败任务。若失败时已生成草稿，先在 Releases 中确认并删除该草稿，再重跑。

## 编辑已发布版本的说明

在默认分支更新 `发布/RELEASE_NOTES.md` 后，工作流会将说明同步到清单对应的 GitHub Release。更新安装包或其他下载附件时，请发布新的版本和标签。
