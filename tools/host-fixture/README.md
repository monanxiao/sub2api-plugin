# sub2api 安装器参考源码

这三个文件按字节保留自原工作区的 `host/sub2api/backend/internal/service/`。原宿主基于 Wei-Shaw/sub2api v0.2.26，提交 `9494105c7e350937a61bd78b3f913a5a10867f58`。

| 文件 | SHA-256 |
| --- | --- |
| `plugin_package.go.txt` | `d52c1bd0dcfb53f1d18b4e7210b332970915e4215642a6737a80007b38413b05` |
| `plugin_manifest.go.txt` | `416d1a295a405d386ae3d5ab57e7aded65eaa7b8c5e5129d5824815b534f684d` |
| `plugin_compatibility.go.txt` | `aa8fecad55b8fe7472fdad0f269157d329d9af22228fb5f58e354945b016dae3` |

`tools/check-host-package.cjs` 在临时 Go 模块中编译这三个文件，用一个测试环境变量选择 `RuntimeKey`，验证两种 Linux 入口的安装、信任签名、文件哈希和兼容性。参考文件以 `.txt` 保存，许可沿用项目所附的 sub2api LGPL-3.0。
