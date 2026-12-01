# TS-AIO

面向 Linux / Windows 的 TeamSpeak 管理与多频道点歌台，提供 Web 管理面板、音乐机器人、歌单与播放队列、频道聊天点歌等功能。

使用 GPLv3 许可证，第三方依赖与修改说明见 [THIRD_PARTY.md](THIRD_PARTY.md)。

## 功能

- Web 管理面板：TeamSpeak 服务器连接、账号与角色授权、机器人管理
- 音乐机器人：搜索歌曲、歌单导入、播放队列、封面与状态同步
- 频道聊天点歌：在 TeamSpeak 频道通过指令点歌与控制播放
- 多音源支持与自动回退，登录支持密码、TeamSpeak 在线身份与 OIDC

## 使用方式

### 构建

需要 Go 1.26、Node.js 22.12+ 与 npm：

```bash
./scripts/build.sh          # Linux / macOS
./dist/ts-aio
```

Windows 在 PowerShell 执行 `./scripts/build.ps1`，然后运行 `./dist/ts-aio.exe`。

也提供便携打包脚本 `python3 scripts/release.py`，产物在 `dist/`，音乐工具已包含在包内。

### 首次配置

首次运行会在当前目录生成 `config.yaml` 与 `data/`，管理员账号为 `admin`，密码随机生成。浏览器访问 `http://服务器地址:56000`，密码从配置文件读取。可用 `-config 路径` 指定配置，`-init` 仅生成/检查配置。

在「设置 → 服务器连接」填写 TeamSpeak ServerQuery 地址、虚拟服务器 ID 与账号密码；在「设置 → 账号与授权」管理面板用户与角色。Query 密码在本地加密保存，`data/key` 是解密凭据所需的密钥，迁移或备份时请保留整个 `data/` 目录。

### 频道点歌指令

在机器人所在频道发送：

```text
!点歌 晴天
!歌单 <歌单链接>
!暂停
!继续
!切歌
!音量 50
!队列
!帮助
```

完整指令列表可用 `!帮助` 查看。控制指令按频道权限授权。

### 验证

```bash
npm run check --prefix web
go test -race ./internal/panel
```

配置修改后重启生效。HTTPS 可设置 `tls_cert` 与 `tls_key`，使用反向代理时设置 `public_url`。
