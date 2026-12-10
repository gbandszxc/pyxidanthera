# ADR 0064：仓库地址与发行文件名统一小写

- 状态：已接受
- 日期：2026-12-10
- 补充：[ADR 0062](0062-pyxidanthera-brand.md) 的产品命名、发布地址与安装路径。

2.0.0 使用 `gbandszxc/pyxidanthera` 作为仓库地址、Go 模块路径和更新源。
MyGo 的构建名为 `pyxidanthera`，应用包、可执行文件、安装包与归档统一用小写文件名。
应用窗口和菜单、Windows 安装程序与 GitHub Release 继续显示品牌名 Pyxidanthera。

由 MyGo 按小写名称生成应用包和可执行文件，再制作安装包与更新归档。macOS 签名及公证
校验使用同名应用包。应用标识、更新验签公钥与用户数据目录沿用 ADR 0062 的配置。
