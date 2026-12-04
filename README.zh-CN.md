<div align="center">

<img src="web/public/favicon.svg" width="72" height="72" alt="">

# Cairn

**开源的 Linux 服务器管理面板**

[English](README.md) | 简体中文

[![Release](https://img.shields.io/github/v/release/Kobayashi-classmate/Cairn?include_prereleases&label=release)](https://github.com/Kobayashi-classmate/Cairn/releases)
[![CI](https://github.com/Kobayashi-classmate/Cairn/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Kobayashi-classmate/Cairn/actions/workflows/ci.yml)
[![License: AGPL-3.0-only](https://img.shields.io/badge/license-AGPL--3.0--only-blue)](LICENSE)

</div>

> *Cairn*（石标）：登山路上由行人一块块垒起的石堆，每一座都独立矗立，连起来就标出了一条路。
> 每台服务器上的 Cairn 也是这样：各自是一个独立、完整的面板。

> [!NOTE]
> **测试版。** 0.2.0-beta.1 已作为预发布版发布。它在前两个里程碑（平台底座、建站核心）之上加入了 Docker 管理；前两个里程碑已通过全面的真机验收，Docker 已在所有支持的系统版本的虚拟机上测试过。请先在测试服务器上试用，暂不要用于生产环境，发现问题欢迎[反馈](https://github.com/Kobayashi-classmate/Cairn/issues)。

## 目录

- [功能](#功能)
- [支持的系统](#支持的系统)
- [快速开始](#快速开始)
- [更新](#更新)
- [安全](#安全)
- [卸载](#卸载)
- [路线图](#路线图)
- [从源码构建](#从源码构建)
- [许可证](#许可证)

## 功能

| 方面 | 内容 |
|---|---|
| **网站** | 静态网站；PHP 网站（多个 PHP 版本并存，每个网站一个 PHP-FPM 池和两个系统账号）；反向代理；Node.js、Python、Go、Java、.NET 应用，作为 systemd 服务运行；基于 nginx stream 模块的 TCP、UDP 四层代理 |
| **证书** | ACME 签发（Let's Encrypt、ZeroSSL、Google Trust Services 或自定义 CA），HTTP-01，或经 Cloudflare、DNSPod、阿里云、华为云、Route 53、GoDaddy、火山引擎、西部数码、RFC 2136 做 DNS-01；也可以上传；自动续期，网站和面板自己都能用 |
| **软件** | nginx、PHP 及其扩展、MariaDB、MySQL、PostgreSQL、Redis、Valkey、Node.js、Python、Go、Java（Temurin）、.NET。来自发行版的软件源或上游官方软件源，锁定确切版本；运行时按各项目官方的校验值核对。安装时从不卸掉别的软件包 |
| **数据库** | MariaDB 或 MySQL、PostgreSQL、Redis 或 Valkey：库、用户和授权、远程访问、转储和恢复，以及 Redis 的键浏览器 |
| **Docker** | 从 Docker 官方或发行版的软件源安装 Docker 引擎；容器（日志、资源、终端）、镜像、带版本记录的 Compose 项目、网络、数据卷和清理；对外发布的端口服从面板防火墙。能访问 Docker 就等于拿到 root，所以只有管理员能管理；锁定的服务器拒绝能拿到主机 root 的容器 |
| **文件和终端** | 文件管理器，支持断点续传、在线编辑、压缩解压、回收站和从网址下载；Web 终端，可以保存常用命令，也能在任意目录打开 |
| **任务、日志、备份** | 基于 systemd timer 的计划任务；系统日志、网站日志和 SSH 登录记录；网站、数据库和目录备份到本地或 S3 兼容存储，可选 age 加密，按日、周、月规则保留 |
| **防火墙和 SSH** | 在 nftables、firewalld 或 ufw 上管理端口规则、信任和封禁的地址、端口转发，没有确认的修改 60 秒后回滚；SSH 设置、公钥、端口和会话，以及限制谁能访问 SSH 和面板 |
| **主机** | 主机名、时区、时间同步、swap、系统更新、自动安全更新和软件源镜像 |
| **账号和 API** | 两步验证（TOTP），管理员、运维、审计三种角色，API 令牌和 OpenAPI 描述，审计日志，邮件和 Webhook 通知 |
| **面板自身** | 安全入口，签名的在线更新（可回滚），自定义标题和 Logo，English 和简体中文，浅色和深色配色，可以用键盘操作，也可以在手机上使用 |

## 支持的系统

| 发行版 | 版本 |
|---|---|
| Debian | 12、13 |
| Ubuntu | 22.04、24.04、26.04 |
| Rocky Linux、AlmaLinux、RHEL | 9、10 |

安装包有 amd64 和 arm64 两种；上面的发行版都在 amd64 的容器和虚拟机里测试过（RHEL 用 Rocky Linux 和 AlmaLinux 代表），arm64 还没有在机器上运行过。在 Enterprise Linux 上 SELinux 保持 enforcing。

## 快速开始

在一台新服务器上，用能执行 `sudo` 的用户运行：

```sh
curl -fsSL https://github.com/Kobayashi-classmate/Cairn/releases/download/v0.2.0-beta.1/install.sh | sudo sh -s -- --version 0.2.0-beta.1
```

测试版和候选版本都属于预发布版，所以要指定版本号。有了正式版以后，用 `https://github.com/Kobayashi-classmate/Cairn/releases/latest/download/install.sh` 不加 `--version` 就会安装最新版本。

安装脚本会：

1. 校验发布的签名校验清单，用 apt-get 或 dnf 安装软件包，不添加任何软件源；
2. 询问面板的默认语言；
3. 列出哪些端口保持放行、哪些正在监听的端口会被关闭，然后启用防火墙。在终端里运行时，会等你另开一个 SSH 连接确认还能登录，否则重新关闭防火墙；
4. 打印一个一次性链接，用来创建第一个管理员。

打开这个链接，创建管理员，然后按初始化向导完成两步验证、软件和防火墙的设置。

> [!IMPORTANT]
> **记下面板的地址。** 新装的面板藏在一个随机的安全入口后面：`https://<服务器>:<端口>/<入口>`，其他地址一律像没有配置站点的 Web 服务器那样返回 404，不透露任何信息。打开过这个地址的浏览器默认保持访问 12 小时，所以请把它加入书签或存进密码管理器。忘了可以在服务器上用 `sudo cairn panel-url` 再查。

进不去了？在服务器的控制台上：

| 丢了什么 | 命令 |
|---|---|
| 面板的地址 | `sudo cairn panel-url` |
| 密码 | `sudo cairn reset-password` |
| 两步验证的设备和恢复码 | `sudo cairn reset-2fa` |
| 换了浏览器不接受的面板证书后打不开页面 | `sudo cairn reset-panel-cert` |
| Basic Auth 的密码 | `sudo cairn basic-auth off` |
| 被防火墙挡在外面的面板或 SSH | `sudo cairn-helper firewall panel-open`、`sudo cairn-helper firewall ssh-open` |
| 被入侵防御封禁的自己的地址（登录失败后，从你的网络连不上 SSH 或面板）；在控制台或从别的网络操作 | `sudo cairn guard unban --all`（或 `sudo cairn guard off`） |
| 某项安全设置让你无法进入面板，或设置错了 | `sudo cairn security defaults` |
| 面板只监听本机，而你无法建立隧道 | `sudo cairn panel-listen all` |

`cairn -h` 列出所有命令，`cairn <命令> -h` 列出该命令的参数。

`install.sh` 的选项：

| 选项 | 作用 |
|---|---|
| `--version X.Y.Z` | 安装指定的版本 |
| `--lang en\|zh-CN` | 面板的默认语言，不再询问 |
| `--no-firewall` | 不动防火墙（以后可以在面板的"防火墙"页开启） |
| `--with-repo` | 改为添加 Cairn 的签名软件源，而不是安装发布的文件 |
| `--yes` | 不问任何问题，用于脚本和 cloud-init |

## 更新

以后的版本在面板里安装（"设置 › 更新"）：更新包带签名，安装前会校验，新版本起不来时自动回滚到原来的版本。不经你同意不会更新。

更新通道在"设置 › 云服务"里设置。默认的"自动"跟随安装的版本：从预发布版（测试版或候选版本）装的面板会收到之后的预发布版和正式版，正式版只收正式版。从 0.1.0-rc.1 或 0.1.0-rc.2 装的面板，要先在那里改成"测试版"，才能收到之后的预发布版。每个版本的改动见[更新日志](CHANGELOG.md)（英文）。

## 安全

- **权限分离。** Web 进程以非特权用户 `cairn` 运行。需要 root 的操作都经过 `cairn-helper`：它只在本机的套接字上监听，只接受一组固定的动作，参数都经过校验。外部程序都以参数数组的方式启动，不经过 shell。
- **隐藏面板。** 不经过安全入口，面板像没有配置站点的 nginx 那样应答（nginx 的 404 页面，不带面板的响应头）；也可以在“设置 › 安全”里改为返回 Go 的最简 404 文本，或者不应答。对面板端口发送明文 HTTP 得不到任何应答，登录页也不显示软件名称和版本。0.3.0-beta.1 及以后生成的自签证书只覆盖你指定的名称或地址（未指定时是主机名），不含 localhost 和回环地址。TLS 握手本身仍能看出是 Go 程序。在安全入口之后还可以开启 HTTP Basic Auth，在登录页之前再要一组用户名和密码。还可以把面板和 SSH 限制为只允许部分地址访问，或者完全不对外（这时经 SSH 隧道访问）。
- **入侵防御。** 反复登录 SSH 或面板失败、或者猜入口地址的地址，会在网络层被封禁一段时间（新安装默认：10 分钟内失败 5 次封 1 小时，屡犯的更久），只封被攻击的服务的端口，nftables、firewalld、ufw 下都一样。登录了面板的管理员始终能连到面板，你列出的地址永远不封；在控制台上用 `sudo cairn guard unban --all` 解除全部封禁。
- **不会把自己锁在外面。** 防火墙的修改没有经新连接确认，60 秒后自动回滚；修改 SSH 端口时旧端口一直保留，直到新端口被外部连上；把面板改到别的端口时，没有从新地址确认就会自动退回。在服务器的控制台上，`cairn-helper firewall ssh-open` 和 `cairn-helper firewall panel-open` 可以重新放开 SSH 和面板。
- **会话。** 浏览器会话要同时具备 Cookie 和一个只有面板页面才持有的密钥；终端和下载使用一次性票据；服务器上的网站收不到面板的 Cookie。敏感操作要再次输入两步验证码（或密码），API 令牌永远不能执行这些操作。
- **应用隔离。** 应用只能监听自己的端口，网站的 PHP 和网站所有者的终端、计划任务都占不到（这需要 cgroup v2，所有支持的发行版默认都是）。
- **审计。** 对服务器和账号的修改都记入审计日志。
- **零遥测。** 不上报任何数据，不强制更新，不需要绑定账号。面板只从项目拉取签名的公开数据（版本索引、官方消息），这一项可以关闭。

详细说明见 [docs/security.zh-CN.md](docs/security.zh-CN.md)：入侵防御计什么、设置在哪里，隐藏的面板仍能被认出的地方，面板在 nginx 或 Cloudflare 后面，隧道模式，登录策略和安全体检。

<details>
<summary><b><code>root_access = "never"</code> 能做什么、不能做什么</b></summary>

服务器上的 root 可以在 `/etc/cairn/config.toml` 里设置它；文件里已经有 `[security]` 一节时，改那一节里的 `root_access`，不要再加一节。面板改不了这个设置。改完后重启 `cairn-helper`。

```toml
[security]
root_access = "never"
```

它会关掉文件管理器的全盘访问、root 终端、以 root 身份运行的计划任务和对 root 公钥的修改，并让服务的配置文件在面板里只能看、不能改。

它**不能**保证在每台服务器上都挡住 root。面板的管理员，或者控制了 Web 进程的攻击者，仍然可以以普通登录用户的身份开终端、添加 SSH 公钥、建计划任务；而能用 `sudo` 的用户就能成为 root。很多云镜像会建一个能免密 `sudo` 的默认用户。在这样的服务器上，如果要依靠这个设置，请先收回登录用户的免密 `sudo`。

</details>

## 卸载

```sh
sudo apt remove cairn     # Debian、Ubuntu：保留面板的配置和数据
sudo apt purge cairn      # 连配置和数据一起删除，但保留本地备份
sudo dnf remove cairn     # Rocky Linux、AlmaLinux、RHEL：保留配置和数据
```

卸载 Cairn 不会碰网站：网站的文件、账号、单元（`cairn-app-*`）和 server 配置，数据库，从面板安装的软件，网站要用的文件（`/etc/nginx/cairn`，nginx.org 的 nginx 在 `nginx.conf` 里会 include 它；`/var/lib/cairn-acme`、`/opt/cairn/runtimes`），Docker 及其容器和 Compose 项目（`/srv/docker`），以及 firewalld 或 ufw 里的规则都会留下，网站照常运行。证书不再自动续期。系统账号 `cairn` 和 `cairn-unpack` 也会留下；面板为安装软件添加的软件源同样留下（`/etc/apt/sources.list.d`、`/etc/apt/keyrings`、`/etc/apt/preferences.d` 里的 `cairn-*` 文件，或者 `/etc/yum.repos.d` 里的 `cairn-*.repo` 及其在 `/etc/pki/rpm-gpg` 里的公钥 `RPM-GPG-KEY-cairn-*`）。

<details>
<summary><b>每条命令保留什么，以及怎样删掉其余内容</b></summary>

| 内容 | `apt remove cairn` | `apt purge cairn` | `dnf remove cairn` |
|---|---|---|---|
| 程序和面板自己的服务单元 | 删除 | 删除 | 删除 |
| 配置（`/etc/cairn`） | 保留 | 删除，但 `/etc/cairn/apps` 里应用网站的环境变量文件保留 | 保留 |
| 面板数据（`/var/lib/cairn`：数据库、密钥、上传文件、Logo） | 保留 | 删除 | 保留 |
| 本地备份和数据库转储（`/var/lib/cairn/backups`） | 保留 | **保留**（设置 `CAIRN_PURGE_BACKUPS=1` 时删除） | 保留 |
| 助手进程的状态（`/var/lib/cairn-helper`：备份计划及其存储桶设置、证书、更新包） | 保留 | 删除 | 保留 |
| 计划任务（`/etc/cairn-cron`、`cairn-cron-*` 单元） | 保留，已停止 | 删除 | 保留，已停止 |
| Cairn 的防火墙（nftables 表 `cairn`、`cairn_forward` 和 `cairn_docker`、`/etc/cairn-firewall`，单元 `cairn-dockerguard` 和 `cairn-docker-forward`） | 表在重启前仍然生效，文件保留 | 删除 | 同 `apt remove` |
| 面板和应用端口的端口防护（`cairn-appguard.service`、nftables 表 `cairn_appguard`） | 停止，删除它的表；应用照常运行 | 连同它的 drop-in 一起删除 | 同 `apt remove` |
| 终端配色脚本（`/etc/profile.d/cairn-term.sh`，只在面板的终端里起作用） | 保留 | 删除 | 删除（改动过的保留为 `.rpmsave`） |

- `apt remove` 或 `dnf remove` 之后重新安装，Cairn 沿用保留的数据，并重新启用计划任务和防火墙。
- `apt purge` 之后重新安装是一个新面板；保留下来的备份在"文件"页的备份目录里，数据库转储在"数据库"页里。备份计划和存储桶设置已经删除，存储桶里的副本不受影响。加密的备份要用你建计划时自己保存的私钥解密：Cairn 从不保存私钥。
- 连备份一起清除：`sudo CAIRN_PURGE_BACKUPS=1 apt purge cairn`（变量要写在 `sudo` 后面，`sudo` 会丢掉其它环境变量）。已经清除过的：`sudo rm -rf /var/lib/cairn`。
- RPM 没有清除这一步。要像 `apt purge` 那样删掉 `dnf remove` 留下的内容：

```sh
sudo rm -rf /etc/cairn-cron /etc/systemd/system/cairn-cron-*.service /etc/systemd/system/cairn-cron-*.timer
sudo systemctl daemon-reload
sudo nft delete table inet cairn; sudo nft delete table inet cairn_forward; sudo nft delete table inet cairn_docker; sudo nft delete table inet cairn_appguard
sudo rm -rf /etc/systemd/system/cairn-appguard.service.d
sudo rm -rf /var/lib/cairn-helper /var/lib/cairn-unpack /etc/cairn-firewall /etc/sysctl.d/60-cairn-forward.conf
# 保留应用网站的环境变量文件（/etc/cairn/apps）和备份；
# 要连备份一起删除，再加上 "sudo rm -rf /var/lib/cairn"。
sudo find /etc/cairn -mindepth 1 -maxdepth 1 ! -name apps -exec rm -rf {} +
sudo find /var/lib/cairn -mindepth 1 -maxdepth 1 ! -name backups -exec rm -rf {} +
```

</details>

## 路线图

已有设计，尚未实现：

- 应用商店、WordPress 管理；面板的数据库和缓存改在 Docker 里运行
- AI 只通过 API 接入（云厂商的服务或你自己部署的推理引擎）：AI 网关、运维助手和 MCP 服务端；Cairn 不会自带模型
- 监控告警、更多通知渠道、安全中心、WAF、日志分析、邮局、FTP 和 SFTP 账号、DNS 解析记录、迁移工具
- 节点管理：一个面板管理其他面板，每台服务器仍然可以从自己的地址管理
- 更多发行版、loong64、更多语言，以及 WebAuthn 登录

## 从源码构建

每个构建步骤都在容器里执行，一台装有 Docker 和 `make` 的机器就够了：

```sh
make build package                # amd64；arm64 加 ARCH=arm64
```

把适合目标系统的安装包从 `dist/` 复制到测试服务器上，然后：

```sh
sudo apt-get install ./cairn_*_amd64.deb      # Debian、Ubuntu
sudo dnf install ./cairn-*.x86_64.rpm         # Rocky Linux、AlmaLinux、RHEL
sudo cairn setup-link                         # 打印一次性的初始化链接，用来创建第一个管理员
```

这样安装的面板不会动防火墙，可以在面板的"防火墙"页面开启。

**技术栈：** Go（三个静态链接的程序：`cairn-web`、`cairn-helper` 和命令行 `cairn`）· SQLite · Vue 3、TypeScript、Tailwind CSS 和 Reka UI (shadcn-vue) · systemd · deb 和 rpm 安装包。

## 许可证

[GNU Affero General Public License v3.0](LICENSE)（`AGPL-3.0-only`）。本项目自己的源文件以 `SPDX-License-Identifier: AGPL-3.0-only` 这一行开头，按各语言的注释写法书写。第三方代码保留各自的许可头：`web/src/components/ui` 里的界面组件基于 shadcn-vue，采用 [MIT 许可证](web/src/components/ui/LICENSE)。
