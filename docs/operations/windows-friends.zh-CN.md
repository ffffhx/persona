# Windows 朋友上手与更新指南

适用于 Windows 10 / 11 x64。用平时登录电脑的账户打开 PowerShell 5.1 或 7，无需管理员权限。电脑运行 Persona Link 和节点，Hub 建议放在 Linux x64 或 Apple 芯片的 Mac 上。请只连接你信任的 Hub，配对后对方可以操作这台电脑上的会话和文件。

## 第一次安装

1. 确认能打开 [ffffhx/persona 的最新正式版](https://github.com/ffffhx/persona/releases/latest)。在发布页下载 [install-windows.ps1](https://github.com/ffffhx/persona/releases/latest/download/install-windows.ps1)。如果还没有这个文件，请等维护者完成首次发版。
2. 请 Hub 管理员在 Web 的「添加电脑」里选 Windows，复制一次性配对链接私下发给你。电脑需要能访问链接中的 Hub。不要把链接贴进命令、截图或群聊。
3. 在下载脚本的文件夹里打开 PowerShell，核对文件来源后运行下面这行。看到 `Pairing link` 后粘贴链接并回车，输入会隐藏。

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

脚本会检查版本、校验压缩包和解压后的程序，安装到默认目录 `%USERPROFILE%\.persona\bin`，再注册并启动「Persona Link」计划任务。请管理员确认 Web 里电脑已上线。以后登录 Windows 就会在后台运行，注销后不会继续工作。无需打开端口或保留 PowerShell 窗口。

## 以后怎么更新

Hub 在正式发布通道启动约一分钟后检查，此后每小时检查一次。也可以在 Web 设置的 Hub 更新区域手动检查，查看当前版、最新版和更新说明。请管理员确认来源是 `ffffhx/persona`，并按需开启 Hub 自动更新和节点自动更新两个开关。**节点跟随 Hub 的版本**，由 Hub 在满足空闲和兼容条件后下发。没有启用节点自动更新时，管理员也可以在电脑详情中重新部署。

需要自己检查或升级时，在脚本目录按需运行其中一行。手动升级会重启本机 Link 和节点，请先保存工作。升级保留配对，建议等 Hub 升级后再操作。

```powershell
# 查看连接状态
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1 -Action Status
# 只检查版本和说明
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1 -Action Check
# 同时更新 Link 和节点
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1 -Action Update
# 仅在需要重新配对时使用新链接
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1 -Action Pair
```

## 常见问题

- **找不到下载或校验失败**。检查网络和发布页，稍后重新下载脚本再试。需要能直接下载公开资产。不要关闭校验或改用其他仓库。SHA256SUMS 能检查文件完整性，发布者身份仍需自己核对。
- **配对过期或一直离线**。请管理员重新生成链接。首次安装未完成就重新运行安装命令。安装完成后用 Pair。检查任务计划程序中的「Persona Link」是否启用。
- **程序被占用**。先等本次更新完成。在线升级会把运行中的程序移到同目录的 `.old` 文件，启动新版本后清理。不要自行删备份或整个配置目录。若更新回退，先查 Status，再请管理员查看 Web 更新记录。
- **找不到工具**。Codex、AGY 和终端工具需单独安装并在当前用户下登录。AGY 使用原生 `agy.exe` 和带内置 SQLite 的 Node.js，建议 22.18 或更新版本。需要 Git Bash 的终端请安装 Git for Windows。安装后重新登录。Windows 使用标准 AGY 配置，支持本地记录计量，依赖 macOS 钥匙串的主动额度刷新不可用。健康页通过 Web 访问已有 Hub，安装脚本不携带个人数据。
