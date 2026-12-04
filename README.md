<div align="center">

<img src="web/public/favicon.svg" width="72" height="72" alt="">

# Cairn

**An open-source control panel for Linux servers**

English | [简体中文](README.zh-CN.md)

[![Release](https://img.shields.io/github/v/release/Kobayashi-classmate/Cairn?include_prereleases&label=release)](https://github.com/Kobayashi-classmate/Cairn/releases)
[![CI](https://github.com/Kobayashi-classmate/Cairn/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Kobayashi-classmate/Cairn/actions/workflows/ci.yml)
[![License: AGPL-3.0-only](https://img.shields.io/badge/license-AGPL--3.0--only-blue)](LICENSE)

</div>

> A *cairn* is a pile of stones raised by passing hikers, one stone at a time. Each one stands on its own, and together they mark the trail.
> Cairn works the same way: every server runs its own complete, independent panel.

> [!NOTE]
> **Beta.** Version 0.2.0-beta.1 is published as a pre-release. It adds Docker management to the first two milestones (the platform and web hosting), which have passed a full acceptance test on real machines; Docker has been tested in virtual machines of every supported release. Try it on test servers, not in production yet, and [report what you find](https://github.com/Kobayashi-classmate/Cairn/issues).

## Contents

- [Features](#features)
- [Supported systems](#supported-systems)
- [Quick start](#quick-start)
- [Updates](#updates)
- [Security](#security)
- [Uninstall](#uninstall)
- [Roadmap](#roadmap)
- [Building from source](#building-from-source)
- [License](#license)

## Features

| Area | What you get |
|---|---|
| **Websites** | Static sites, PHP sites (several PHP versions side by side, a PHP-FPM pool and two system accounts per site), reverse proxies, Node.js, Python, Go, Java and .NET applications run as systemd services, and TCP/UDP proxies on nginx's stream module |
| **Certificates** | ACME (Let's Encrypt, ZeroSSL, Google Trust Services or your own CA) by HTTP-01 or DNS-01 through Cloudflare, DNSPod, Alibaba Cloud, Huawei Cloud, Route 53, GoDaddy, Volcengine, West.cn or RFC 2136; uploaded certificates; automatic renewal, for the sites and for the panel |
| **Software** | nginx, PHP and its extensions, MariaDB, MySQL, PostgreSQL, Redis, Valkey, Node.js, Python, Go, Java (Temurin), .NET. From the distribution's repositories or the official upstream ones, exact versions pinned, runtimes checked against the projects' official checksums. An install never removes other packages |
| **Databases** | MariaDB or MySQL, PostgreSQL, Redis or Valkey: databases, users and grants, remote access, dumps and restores, a key browser for Redis |
| **Docker** | Docker Engine from Docker's or the distribution's repository; containers with logs, resources and a terminal; images, Compose projects with versions, networks, volumes and cleanup; published ports follow the panel's firewall. Access to Docker is access to root, so it is managed by administrators only, and a locked server refuses containers that would reach root on the host |
| **Files and terminal** | A file manager with resumable uploads, an editor, archives, a trash and downloads from a URL; a web terminal with saved commands, also opened in any folder |
| **Tasks, logs, backups** | Scheduled tasks on systemd timers; the system journal, site logs and SSH sign-ins; backups of sites, databases and folders to local disk or S3-compatible storage, optionally encrypted with age, with daily, weekly and monthly retention |
| **Firewall and SSH** | Port rules, trusted and blocked addresses and port forwards on nftables, firewalld or ufw, rolled back after 60 seconds unless confirmed; SSH settings, keys, port and sessions, and limits on who may reach SSH and the panel |
| **Host** | Host name, time zone, time sync, swap, system updates, automatic security updates and package mirrors |
| **Accounts and API** | Two-step sign-in (TOTP), administrator, operator and auditor roles, API tokens with an OpenAPI description, an audit log, notifications by e-mail or webhook |
| **The panel** | A secret entry address, signed online updates with rollback, your own title and logo, English and Simplified Chinese, light and dark schemes, usable with the keyboard and on phones |

## Supported systems

| Distribution | Versions |
|---|---|
| Debian | 12, 13 |
| Ubuntu | 22.04, 24.04, 26.04 |
| Rocky Linux, AlmaLinux, RHEL | 9, 10 |

Packages are built for amd64 and arm64; the distributions above are tested in containers and virtual machines on amd64 (Rocky Linux and AlmaLinux stand in for RHEL), while arm64 has not yet run on a machine. On Enterprise Linux, SELinux stays in enforcing mode.

## Quick start

On a fresh server, as a user who can use `sudo`:

```sh
curl -fsSL https://github.com/Kobayashi-classmate/Cairn/releases/download/v0.2.0-beta.1/install.sh | sudo sh -s -- --version 0.2.0-beta.1
```

Beta versions and release candidates are pre-releases, so the version is named. Once a stable version is out, `https://github.com/Kobayashi-classmate/Cairn/releases/latest/download/install.sh` installs the newest one without `--version`.

The installer:

1. checks the release's signed checksum list and installs the package with apt-get or dnf, without adding a package repository;
2. asks for the panel's default language;
3. shows which ports stay open and which listening ones close, then switches the firewall on. At a terminal it waits until you confirm from a new SSH connection that you can still log in, and switches the firewall off again otherwise;
4. prints a one-time link that creates the first administrator.

Then open that link, create the administrator and follow the first-run wizard (two-step sign-in, software, firewall).

> [!IMPORTANT]
> **Keep the panel's address.** A new installation hides the panel behind a random entry address, `https://<server>:<port>/<entry>`: every other address answers the way a web server with no site does, with a 404 that names nothing. A browser that opened it keeps access for 12 hours by default, so bookmark the address or save it in a password manager. `sudo cairn panel-url` prints it again on the server.

Lost access? On the server's console:

| Lost | Command |
|---|---|
| The panel's address | `sudo cairn panel-url` |
| Your password | `sudo cairn reset-password` |
| Your two-step device and recovery codes | `sudo cairn reset-2fa` |
| The page, after a panel certificate browsers refuse | `sudo cairn reset-panel-cert` |
| The Basic Auth password | `sudo cairn basic-auth off` |
| The panel or SSH behind the firewall | `sudo cairn-helper firewall panel-open`, `sudo cairn-helper firewall ssh-open` |
| Your address, blocked by intrusion prevention (SSH or the panel stopped answering from your network after failed sign-ins); from the console or another network | `sudo cairn guard unban --all` (or `sudo cairn guard off`) |
| A security setting locks you out or was set wrong | `sudo cairn security defaults` |
| The panel listens on this machine only and you cannot open a tunnel | `sudo cairn panel-listen all` |

`cairn -h` lists every command, and `cairn <command> -h` its flags.

Options of `install.sh`:

| Option | Effect |
|---|---|
| `--version X.Y.Z` | install exactly this version |
| `--lang en\|zh-CN` | the panel's default language, without asking |
| `--no-firewall` | leave the firewall alone (the panel's Firewall page can switch it on later) |
| `--with-repo` | add Cairn's signed package repository instead of installing the release's file |
| `--yes` | ask nothing: for scripts and cloud-init |

## Updates

Later versions are installed from the panel (Settings › Updates): updates are signed, checked before they are installed, and rolled back if the new version does not start. Nothing is updated without you.

The update channel is set under Settings › Cloud service. **Automatic**, the default, follows the installed version: a panel installed from a pre-release (a beta or a release candidate) is offered later pre-releases and stable releases, and a stable one only stable releases. Panels installed from 0.1.0-rc.1 or 0.1.0-rc.2 have to choose **Beta** there once to be offered later pre-releases. The [changelog](CHANGELOG.md) lists every change.

## Security

- **Privilege separation.** The web process runs as the unprivileged user `cairn`. Work that needs root goes through `cairn-helper`, which listens only on a local socket and accepts a fixed set of actions with checked parameters. Programs are started with argument lists, never through a shell.
- **Hidden panel.** Without the entry address the panel answers like an nginx with no site configured (its 404 page, none of the panel's headers); under Settings › Security it can instead answer with Go's minimal 404 text or not at all. Plain HTTP sent to the panel's port gets no answer, and the sign-in page names neither the software nor its version. A self-signed certificate made by 0.3.0-beta.1 or later covers only the name or address you give it (or the host name): no localhost, no loopback address. The TLS handshake itself still looks like a Go program's. Behind the entry address, HTTP Basic Auth can ask for a second user name and password before the sign-in page. Who may reach the panel and SSH can be limited to some addresses, or to none (then through an SSH tunnel).
- **Intrusion prevention.** Addresses that keep failing to sign in to SSH or the panel, or guess at the entry address, are blocked at the network level for a while (on a new installation: 5 failures in 10 minutes, an hour, longer for repeat offenders), on the attacked service's ports, with nftables, firewalld or ufw alike. An administrator signed in to the panel keeps reaching it, the addresses you list are never blocked, and `sudo cairn guard unban --all` lifts every block from the console.
- **No lock-outs.** Firewall changes roll back after 60 seconds unless confirmed over a new connection; an SSH port change keeps the old port until the new one is reached from outside; a move of the panel to another port goes back unless confirmed from the new address. From the server's console, `cairn-helper firewall ssh-open` and `cairn-helper firewall panel-open` open SSH and the panel again.
- **Sessions.** A browser session needs its cookie and a key only the panel's pages hold; terminals and downloads use one-time tickets; websites on the server never receive the panel's cookies. Sensitive operations ask for your two-step code (or password) again, and API tokens can never perform them.
- **Isolation of apps.** An application listens only on its own port; neither the sites' PHP nor the terminals and scheduled tasks of site owners can take it (this needs cgroup v2, the default on every supported distribution).
- **Audit.** Changes to the server and to accounts are recorded in the audit log.
- **No telemetry.** Nothing is reported, updates are never forced, and there is no account to bind. The panel fetches only signed public data from the project (the release index, official messages), and that can be switched off.

[docs/security.md](docs/security.md) has the details: what intrusion prevention counts and where its settings are, what still identifies a hidden panel, the panel behind nginx or Cloudflare, tunnel mode, the sign-in policies and the security check-up.

<details>
<summary><b>What <code>root_access = "never"</code> does, and does not do</b></summary>

Root on the server can set this in `/etc/cairn/config.toml`; if the file already has a `[security]` table, change `root_access` there rather than adding a second one. The panel cannot change it. Restart `cairn-helper` afterwards.

```toml
[security]
root_access = "never"
```

It turns off full-disk access in the file manager, root terminals, scheduled tasks that run as root and changes to root's SSH keys, and makes the configuration files of services read-only in the panel.

It does **not** keep root out of reach on every server. An administrator of the panel, or an attacker who controls the web process, can still open a terminal, add an SSH key or create a scheduled task as an ordinary login user, and a user who can use `sudo` can become root. Many cloud images create a default user with passwordless `sudo`. On such a server, take passwordless `sudo` away from login users if you rely on this setting.

</details>

## Uninstall

```sh
sudo apt remove cairn     # Debian, Ubuntu: keeps the panel's configuration and data
sudo apt purge cairn      # also deletes them, except local backups
sudo dnf remove cairn     # Rocky Linux, AlmaLinux, RHEL: keeps configuration and data
```

Removing Cairn never touches the websites: their files, accounts, units (`cairn-app-*`) and server blocks, the databases, the software installed from the panel, the files the sites use (`/etc/nginx/cairn`, which the `nginx.conf` of nginx.org's nginx includes, `/var/lib/cairn-acme`, `/opt/cairn/runtimes`), Docker with its containers and Compose projects (`/srv/docker`) and the rules in firewalld or ufw all stay, and the sites keep running. Certificates are no longer renewed. The `cairn` and `cairn-unpack` system accounts stay as well, and so do the package repositories the panel added for software (the `cairn-*` files in `/etc/apt/sources.list.d`, `/etc/apt/keyrings` and `/etc/apt/preferences.d`, or `cairn-*.repo` in `/etc/yum.repos.d` with its key `RPM-GPG-KEY-cairn-*` in `/etc/pki/rpm-gpg`).

<details>
<summary><b>What each command keeps, and deleting the rest</b></summary>

| What | `apt remove cairn` | `apt purge cairn` | `dnf remove cairn` |
|---|---|---|---|
| Programs and the panel's service units | removed | removed | removed |
| Configuration (`/etc/cairn`) | kept | removed, except app sites' environment files in `/etc/cairn/apps` | kept |
| Panel data (`/var/lib/cairn`: database, keys, uploads, the logo) | kept | removed | kept |
| Local backups and database dumps (`/var/lib/cairn/backups`) | kept | **kept** (removed with `CAIRN_PURGE_BACKUPS=1`) | kept |
| Helper state (`/var/lib/cairn-helper`: backup plans with their bucket settings, certificates, update packages) | kept | removed | kept |
| Scheduled tasks (`/etc/cairn-cron`, `cairn-cron-*` units) | kept, stopped | removed | kept, stopped |
| Cairn's firewall (nftables tables `cairn`, `cairn_forward` and `cairn_docker`, `/etc/cairn-firewall`, the units `cairn-dockerguard` and `cairn-docker-forward`) | tables stay loaded until reboot, files kept | removed | as with `apt remove` |
| The port guard of the panel's and the apps' ports (`cairn-appguard.service`, nftables table `cairn_appguard`) | stopped, its table deleted; the apps keep running | removed, with its drop-in | as with `apt remove` |
| Terminal colours (`/etc/profile.d/cairn-term.sh`, which acts only in the panel's terminal) | kept | removed | removed (kept as `.rpmsave` if you changed it) |

- Installed again after `apt remove` or `dnf remove`, Cairn carries on with the kept data and turns the scheduled tasks and the firewall back on.
- After `apt purge`, a new installation starts a new panel; the kept backups are in the Files page's backups root and the database dumps on the Databases page. Backup plans and their bucket settings are gone, but the copies in buckets are not. Encrypted backups need the private key you kept when you made the plan: Cairn never stores it.
- To purge the backups too: `sudo CAIRN_PURGE_BACKUPS=1 apt purge cairn` (after `sudo`, which drops other environment variables). If the package is already purged: `sudo rm -rf /var/lib/cairn`.
- RPM has no purge step. To delete what `dnf remove` keeps, as `apt purge` would:

```sh
sudo rm -rf /etc/cairn-cron /etc/systemd/system/cairn-cron-*.service /etc/systemd/system/cairn-cron-*.timer
sudo systemctl daemon-reload
sudo nft delete table inet cairn; sudo nft delete table inet cairn_forward; sudo nft delete table inet cairn_docker; sudo nft delete table inet cairn_appguard
sudo rm -rf /etc/systemd/system/cairn-appguard.service.d
sudo rm -rf /var/lib/cairn-helper /var/lib/cairn-unpack /etc/cairn-firewall /etc/sysctl.d/60-cairn-forward.conf
# Keeps app sites' environment files (/etc/cairn/apps) and the backups;
# add "sudo rm -rf /var/lib/cairn" to delete the backups too.
sudo find /etc/cairn -mindepth 1 -maxdepth 1 ! -name apps -exec rm -rf {} +
sudo find /var/lib/cairn -mindepth 1 -maxdepth 1 ! -name backups -exec rm -rf {} +
```

</details>

## Roadmap

Designed, not yet implemented:

- An app store and WordPress management; the panel's databases and caches running in Docker
- AI through APIs only (cloud providers or inference engines you run): an AI gateway, an ops assistant and an MCP server; Cairn will not ship a model of its own
- Monitoring and alerts, more notification channels, a security center, a WAF, log analysis, a mail server, FTP and SFTP accounts, DNS records and migration tools
- Node management: one panel managing others, every server still manageable at its own address
- More distributions, loong64, more languages, and signing in with WebAuthn

## Building from source

Every build step runs in a container, so a machine with Docker and `make` is enough:

```sh
make build package                # amd64; add ARCH=arm64 for arm64
```

Copy the package for your system from `dist/` to a test server, then:

```sh
sudo apt-get install ./cairn_*_amd64.deb      # Debian, Ubuntu
sudo dnf install ./cairn-*.x86_64.rpm         # Rocky Linux, AlmaLinux, RHEL
sudo cairn setup-link                         # the one-time link that creates the first administrator
```

Installed this way, the panel leaves the firewall alone; its Firewall page switches it on.

**Tech stack:** Go (three statically linked programs: `cairn-web`, `cairn-helper` and the `cairn` command) · SQLite · Vue 3, TypeScript, Tailwind CSS and Reka UI (shadcn-vue) · systemd · deb and rpm packages.

## License

[GNU Affero General Public License v3.0](LICENSE) (`AGPL-3.0-only`). The project's own source files start with the line `SPDX-License-Identifier: AGPL-3.0-only` in each language's comment syntax. Third-party code keeps its own license header: the interface components in `web/src/components/ui` are based on shadcn-vue and are [MIT-licensed](web/src/components/ui/LICENSE).
