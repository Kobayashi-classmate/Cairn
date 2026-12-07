# Changelog

Everything a Cairn user or administrator can notice is recorded here, newest
first. The release notes on GitHub and in every panel are taken from this
file. Each version lists its changes under the sections Added, Changed,
Removed, Fixed, Security and Upgrade notes, in that order. Versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.3.0-beta.1] - 2026-12-07

### Added

- HTTP Basic Auth in front of the panel, set by administrators under
  Settings › General with a re-authentication: a browser that opened the
  entry address is asked for a user name and password of their own
  before the sign-in page, while one without the entry address still
  gets the plain 404. Once the credentials are right, the browser is let
  in for the entry's hours. API tokens pass without it. Turning it on,
  changing it and turning it off is audited and notifies administrators.
- Failed Basic Auth attempts are throttled like sign-ins, count toward
  lockout notices and write the same journal line as a failed sign-in,
  with `reason=basic`.
- `sudo cairn basic-auth off` turns Basic Auth off from the server's
  console when its password is lost; `cairn basic-auth` tells whether it
  is on.
- Intrusion prevention: an address that fails to sign in to SSH or the
  panel too often (5 times in 10 minutes) is blocked from that service's
  port for an hour, and for twice as long each time it comes back, up to
  a week. Failed Basic Auth attempts count as the panel's. The blocks
  live in an nftables table of their own (`inet cairn_guard`), so they
  work with nftables, ufw and firewalld and with the firewall switched
  off, end by themselves, and survive a restart. The firewall's trusted
  addresses are never blocked. It runs as a service of its own,
  `cairn-guard`, with access to nothing but the journal and its table.
- Intrusion prevention has a tab on the Firewall page: the switch and
  whether it is working, the settings of the SSH and panel sources
  (failures, window, block time, the service's ports or every port),
  the addresses blocked now with what was tried, the blocks that
  ended, the list of addresses never blocked, blocking an address by
  hand and lifting blocks. Changes take a re-authentication and are
  audited; operators and auditors can look. The dashboard says whether
  it is on, SSH sign-in records and the audit log mark blocked
  addresses, and the system journal has a Security group.
- While an administrator works in the panel, their address can always
  reach the panel (for 30 minutes from their last request), whatever
  blocks it elsewhere; it is not let off for SSH. API tokens do not
  count.
- Notifications for intrusion prevention: an address was blocked
  (information; at most 20 a check, the rest counted in one), addresses
  blocked for the third time or more (one warning a check), and
  intrusion prevention not working, working again, or its records
  reset.
- New installs have intrusion prevention on, with the address the
  installer was run from over SSH on its list of addresses never
  blocked. Upgraded installs keep it off.
- `sudo cairn guard` lists the blocked addresses; `sudo cairn guard
  unban ADDRESS` (or `--all`) lifts blocks and `sudo cairn guard off`
  switches intrusion prevention off, from the server's console when your
  own address was blocked.
- Security settings under Settings › Security: how long a sign-in lasts
  without activity (2 hours by default, 5 minutes to 24 hours), how long
  it lasts at most (12 hours, 1 hour to 7 days) and how long a
  re-authentication for sensitive operations lasts (10 minutes, 1 minute
  to 1 hour) can be changed while the panel runs, with a
  re-authentication. A change applies at once to every signed-in
  session: a shorter time ends the sessions it no longer covers, a
  longer one never extends a session beyond what it was given at
  sign-in. Changes are audited and notify administrators.
- Trusted proxies: a panel behind a reverse proxy or a CDN can name it
  under Settings › Security, with the header that carries the client's
  address (X-Forwarded-For, recommended, or X-Real-IP, CF-Connecting-IP
  or True-Client-IP). Sign-in limits, Basic Auth limits, API token
  source addresses, sign-in notices, the audit log and the failed
  sign-in journal line then use the client's real address. The page
  shows which address the panel sees for you, and warns when your
  request came through a proxy that is not listed. List a proxy only
  when the panel's port cannot be reached past it, and only with a
  header the proxy sets itself.
- Firewall changes and moves of the panel's port made through a
  trusted proxy refuse to block either your own address or the proxy's.
- Intrusion prevention counts requests that guess at the panel's
  secret entry address as a third source, on by default: 20 in 10
  minutes block the address from the panel's port for an hour. Only
  requests someone makes on their own count, not what other web pages,
  open panel tabs or unlisted proxies send, nor those from addresses an
  administrator worked from in the last 7 days. A load balancer or
  monitor that checks the panel's port belongs on the trusted proxies
  or the never-blocked list.
- Failed API token checks are logged like failed sign-ins
  (`reason=token`) and count toward intrusion prevention's panel
  source: a script that keeps trying a revoked token gets its host
  blocked. A token that stopped working for being unused does not
  count.
- Behind trusted proxies, the panel itself keeps out the clients that
  intrusion prevention blocked from the panel, since the network cannot
  tell them apart there. Trusted proxies are never blocked from the
  panel; on SSH they are blocked like anyone.
- Advanced intrusion prevention settings: the longest repeated block,
  when an address is forgotten, how long ended blocks are kept, how
  long an administrator's address keeps reaching the panel and for how
  many days it is not counted for entry probes. `cairn guard` shows
  them.
- A security setting for the lowest TLS version the panel accepts: TLS
  1.2 (the default, as before) or TLS 1.3 only. It applies to new
  connections at once; the Security page shows the TLS version of your
  own connection and warns before a choice that would cut off your
  browser. `sudo cairn security defaults tls_min_version` undoes it.
- The panel can listen on the server itself only (127.0.0.1 and ::1),
  reached through an SSH tunnel: Settings › Panel shows the tunnel
  command and the address to open, and the switch is rolled back after
  two minutes unless it is confirmed through the tunnel. The firewall
  then no longer opens the panel's port, the self-signed certificate is
  made for localhost, and `sudo cairn panel-url` prints the tunnel.
  `sudo cairn panel-listen all` switches back at once from the console.
- While the panel listens on the server itself only, the SSH sessions
  that carry tunnels to it are protected: firewall changes and bans
  that would cut them off are refused, their addresses are not blocked
  on SSH while a tunnel is open, and the address a switch was confirmed
  through is never blocked until the panel listens on all addresses
  again. The settings page and the dashboard warn when the panel's
  service has not restarted after a switch.
- More security settings under Settings › Security, each with its
  default equal to what was fixed before, and a standing notice on any
  that is set weaker than its default: the sign-in limits (failures
  before the first wait, the first wait, the longest wait per address
  and per user name; they also govern re-entering the password, Basic
  Auth, the setup link and API token checks), the shortest password for
  new passwords, and for API tokens the longest lifetime, the lifetime
  a new token is offered, and after how many unused days a token stops
  working until its owner re-enables it.
- Two-step verification can be required, for administrators or for
  everyone, with a grace period (7 days by default) counted from when
  the requirement first applied to the account. Until then the account
  works and a banner counts the days; after it, a session or API token
  of the account can do nothing but set two-step verification up, and
  an open terminal ends. Signing in is never refused, so the last
  administrator cannot be shut out, and `cairn reset-2fa` starts the
  grace period again. An account under the requirement cannot remove
  its own second factor.
- A security check-up at the top of Settings › Security, with a line on
  the dashboard: whether the panel's port is open to everyone,
  administrators without two-step verification, the entry address, the
  panel's certificate, API tokens that never expire or are unused,
  intrusion prevention, SSH password sign-in, a proxy that is not
  listed, Basic Auth and re-authentication. It changes nothing by
  itself; each finding leads to where it is fixed, and shows only what
  the reader may see elsewhere.
- `sudo cairn security` lists the security settings with their values,
  defaults and ranges; `sudo cairn security defaults` puts all of them,
  or the ones named, back to their defaults from the server's console.
  The panel takes the change within 30 seconds and notifies
  administrators.
- The sidebar (and the top bar on phones) shows how many tasks are
  running on the server, also those started in another browser or by
  another user whose tasks you can see, and lists them with their
  progress; each opens its output.
- The tasks page filters by category, with the audit log's categories,
  and then offers every kind of task in it.
- The system journal can be filtered by group of services: the panel,
  websites, databases and caches, Docker, SSH and the system.
- A site's web root, and an app's working directory, can be chosen from
  the folders in the site's `app/` folder under Directory & permissions,
  or typed as before.

### Changed

- Requests that did not open the panel's entry address now get the 404
  page of an nginx with no site, without any of the panel's headers,
  instead of a plain-text 404 with them. This applies on upgrade.
  Settings › Security offers the previous plain-text 404 (without the
  headers) or no answer at all instead.
- New self-signed panel certificates cover only the name or address
  they are made for (the host name by default), no longer localhost and
  the loopback addresses, and the name must be an IP address or a host
  name. Existing certificates are kept; regenerate one in the
  certificate settings or with `cairn reset-panel-cert --name` to get
  the new shape. For an SSH tunnel to `https://localhost`, regenerate
  it as `localhost`.
- A page whose entry access ran out sends no more requests. A page
  that gets no answer spaces its requests out, fails changes at once
  instead of sending them late, and stops after a few minutes with a
  reload button.
- The switch for re-authentication before sensitive operations moved
  from Settings › General to Settings › Security.
- A terminal opened in the panel runs at most until an hour after the
  session that opened it would end, instead of a fixed 13 hours; with
  the default settings that is still 13 hours.
- Forms for creating and changing things open as centred dialogs instead
  of a narrow panel from the right, full screen on phones. The larger
  ones (new site, new container, notification channel, backup storage
  and plan, certificate, scheduled task) are split into tabs; a tab with
  an error is marked and shown when saving. The file search opens as a
  large dialog.
- "View log" in the job dock, the overview, the site and certificate
  pages and the setup wizard opens the task's output over the page you
  are on instead of moving to the tasks page; older task links still
  work.
- The site pages say plainly that a site's files go in
  `/srv/www/<code>/app/`, deployed as the site's owner user, that the web
  root, working directory and writable directories are relative to
  `app/`, and that `tmp/` is the site's private temporary folder, not
  served and not backed up. An app's working directory moved from the
  App tab to Directory & permissions.
- A new site's web root (and an app's working directory) is created when
  it does not exist, with the placeholder page in it. Saving a site whose
  web root or working directory is not a folder in `app/` (missing, or a
  link) is refused; existing sites keep working until their settings are
  saved.

### Security

- A scanner that finds the panel's port can no longer recognize Cairn
  by its security headers (the text of their Content-Security-Policy is
  public) or by Go's 404 text. Plain HTTP sent to the port is closed
  without an answer instead of Go's "Client sent an HTTP request to an
  HTTPS server", and `OPTIONS *` no longer gets Go's own 200. The TLS
  handshake still looks like a Go program's.
- The audit log replaces values whose name says password, token, key
  or the like with "[redacted]" at any depth, and the password inside
  a URL, before storing an entry, and cuts very long values. No entry
  written so far held such a value; a container's start command, which
  was stored as given, now has the values of its password options
  masked.
- The update's health check is let past Basic Auth only for the exact
  request the update makes, and never for one that carries a proxy
  header: a reverse proxy on the same host made the panel's version and
  setup state readable from anywhere without the Basic Auth password.

### Upgrade notes

- Intrusion prevention stays off on a server upgraded from an earlier
  version: switch it on under Firewall › Intrusion prevention.
- Requests without the entry address now get nginx's 404 page instead of
  the plain-text "404 page not found": a monitoring check that looked for
  that text needs the new answer, or the old one chosen under Settings ›
  Security.
- A site whose web root or app working directory is not a folder in its
  `app/` folder can no longer be saved until that is corrected; it keeps
  running as it is.

## [0.2.0-beta.1] - 2026-12-03

### Added

- The account menu shows the panel's version and links to its source code
  (the release's tag on GitHub).
- Docker Engine in the software catalog: Docker's own repository on every
  supported release, pinned to its major version (29), and the
  distribution's docker.io where it maintains a line (Ubuntu 29, Debian 13
  26). The Compose and Buildx plugins come with it, and an engine the panel
  installs rotates container logs from the start. On Enterprise Linux 10,
  whose kernel has iptables' extensions only in kernel-modules-extra, Docker
  makes its firewall rules with nftables and the panel keeps IPv4
  forwarding on for it; IPv6 networks there need IPv6 forwarding switched
  on by hand.
- A Docker page, starting with the engine: its version, source and state;
  start, stop and restart; registry mirrors, log rotation and live restore
  (checked with `dockerd --validate`, the previous file put back if Docker
  does not start); and logins to private registries. Docker is managed by
  administrators only, since access to it is access to root; operators and
  auditors can view it. On a server locked with `root_access = "never"`,
  the panel refuses containers that would reach root on the host.
- Containers on the Docker page: the list with state, ports and Compose
  project, filters, and each container's details, logs (followed live, with
  times), resources and processes; start, stop, restart, kill, pause and
  resume (operators too); create a container from an image with its
  command, environment, ports on 127.0.0.1 or all addresses (optionally
  opened in the firewall), volumes and host directories, network, restart
  policy and limits; rename and remove. Creating one asks for the password
  again.
- Terminals in running containers, in the browser, for administrators after
  a re-authentication, audited.
- Images on the Docker page: list, details and layers, pull with the saved
  registry logins (progress in the job), remove, and clean up unused images
  with a preview of what goes. The overview counts the running containers.
- Docker networks, volumes and cleanup on the Docker page: networks with
  their subnets and containers; new bridge networks with a subnet and
  gateway of your choosing, refused when they overlap another network or
  the server's own addresses and routes; containers connected with an alias
  and disconnected; volumes with their size and the containers using them;
  Docker's disk usage by kind, and a cleanup of stopped containers, unused
  networks, dangling or all unused images and the build cache, with unused
  volumes only when ticked. A network or volume is removed only when no
  container, even a stopped one, uses it.
- Compose projects on the Docker page: projects in /srv/docker made from a
  starter, their compose.yaml and .env edited in the code editor and
  checked with `docker compose config` before they are saved, the last 20
  versions kept to compare and restore, deployed (pulling and recreating
  when asked) from the checked copy, started, stopped, taken down and
  deleted, with their services, containers and logs. Projects started
  outside the panel are listed and can be started, stopped and restarted.
  On a locked server, services that would give root on the host are
  refused.
- Ports that containers publish follow the panel's firewall: while it is
  on, other hosts reach a container's port published on every address only
  when a rule lets that port in (with the same sources, trusted and blocked
  addresses, over IPv4 and IPv6), with every firewall backend; a port
  published on 127.0.0.1 is never reachable from other hosts. With the
  firewall off, Docker's default holds.
- A containers tab on the firewall page lists the ports containers publish
  and whether other hosts reach them; administrators open or close them
  there, confirmed like every other firewall change. The rules belong to
  the container or its Compose project and go away with it.
- Containers and Compose projects cannot publish the panel's, SSH's or an
  app site's port, the apps' port range 20000-29999, a layer-4 proxy's or a
  port forward's port, or a port another program listens on.

### Changed

- The sign-in and first-run pages no longer name the software or its
  version: the version and the license moved to the account menu, and the
  password hint no longer names the console command (the README lists the
  commands for lost access).
- A new self-signed certificate covers only localhost, the host name, the
  loopback addresses and the name you give it, no longer every address of
  the server, which anyone connecting could read. Regenerating it under
  Settings › General › Panel certificate suggests the address the browser
  opened the panel at. Existing certificates stay until regenerated.

### Fixed

- On Enterprise Linux, software whose packages state an epoch of 0 is no
  longer reported as a version mismatch after it is installed.
- Port forwards to other hosts work next to Docker when Docker switched
  IPv4 forwarding on itself (its iptables FORWARD policy of DROP dropped
  them): the panel lets them through in Docker's DOCKER-USER chain, also
  after Docker restarts.

## [0.1.0-rc.3] - 2026-12-02

### Added

- Administrators set how many hours (1 to 720) a browser keeps access through
  the entry address under Settings › General, with re-authentication; the
  change is audited, and a shorter time applies at once to browsers that
  opened the address earlier. On the server, `cairn panel-url` shows it and
  `cairn entry-hours -hours N` changes it.
- When a browser's access through the entry address ends while the panel is
  open, the page says so and asks to open the saved entry address again,
  instead of showing errors.
- The first-run wizard shows the panel's full address with a copy button in
  its confirm step and goes on only once you confirm that you saved it.
- Settings › General › Panel certificate can regenerate the self-signed
  certificate, with re-authentication, optionally under a name of your own;
  a host name or IP address is also added to the names it covers. The page
  shows its SHA-256 fingerprint to compare with the one your browser shows,
  which warns again until you trust the new certificate.
  `cairn reset-panel-cert --name NAME` does the same from the server's
  console. The name is kept when the certificate is made anew.
- Administrators can brand the panel under Settings › General › Branding:
  the title at the top of the sidebar (Cairn by default), the browser tab's
  title (by default the sidebar title) and a logo of their own (PNG or JPEG,
  at most 512 KiB and 1024 × 1024 pixels), which also becomes the tab's
  icon. The sign-in and first-run pages show them too, notification and
  e-mail titles start with the sidebar title instead of [Cairn], and the
  changes are audited.
- The browser tab shows an icon, the Cairn mark, when no logo of your own
  is set.

### Changed

- The server card at the top of the sidebar shows only the server's IP
  address by default, masked as before. Administrators can add the host
  name and the operating system, or turn the card off, under Settings ›
  General › Branding.

- The entry address now lets a browser in for a set number of hours, 12 by
  default (the longest a sign-in lasts), counted from opening the address or
  signing in; it is no longer renewed by use. Before, a browser kept access
  for 30 days after its last use.
- The update channel has a third choice, Automatic, now the default: a panel
  running a release candidate is offered the next release candidates, and
  once it runs a stable release only stable releases. Stable and Beta stay
  as they are when chosen. Settings › Cloud service shows what Automatic
  stands for now.
- No install the panel runs removes installed packages any more. When the
  package manager would remove some to install software, a PHP extension, a
  system library or the panel's own update (apt to resolve a conflict, dnf
  to replace a package another one obsoletes), nothing is installed and the
  message names the packages, which you can remove yourself before trying
  again. Before, only systemd-timesyncd was checked; installing MariaDB
  could remove a MySQL client installed by hand, for example. The system's
  updates are refused the same way on Debian and Ubuntu; on EL they may
  replace packages the distribution renamed or split, and the job log names
  them. The online installer no longer lets apt remove installed packages
  either.
- The panel's self-signed certificate no longer names Cairn: its subject is
  the server's host name alone, so the TLS handshake does not reveal the
  panel either. Existing installations keep their certificate (and browsers
  their trust in it) until it is regenerated; Settings › General points out
  one that still names Cairn.

### Upgrade notes

- Panels running 0.1.0-rc.1 or 0.1.0-rc.2 are offered stable releases only
  until they run this version: to be offered it, choose Beta under
  Settings › Cloud service first, or install it with install.sh. After the
  update, a panel follows Automatic unless its /etc/cairn/config.toml names
  a channel: those versions write channel = "stable" there whenever they
  save the file, for example after a change of the default language, the
  entry address or the panel's port, and that choice is kept like one made
  by hand. Choose Automatic under Settings › Cloud service to follow the
  installed version.
- After the update a browser keeps access through the entry address for 12
  hours (or the hours you set) from when it was last given its entry
  cookie, which may already be longer ago: open the saved entry address
  again when the panel asks for it.

## [0.1.0-rc.2] - 2026-12-02

### Added

- A new installation hides the panel behind a secret entry address
  (https://<server>:<port>/<entry>, random at install): every other address
  answers a plain 404 that does not reveal the panel, its API metadata and
  web files included. API tokens keep working without it. The setup link
  printed by the installer and by `cairn setup-link` leads through it.
- Administrators can show the entry address, generate a new one or set their
  own under Settings › General, with re-authentication and a confirmation
  that shows the new address; the old address and every browser's entry
  cookie stop working at once. Changes are audited and notified without the
  address itself. `cairn panel-url` prints the panel's address with its
  entry; `cairn reset-entry` sets a new random one (`--off` removes it)
  without a restart.
- Settings › General can limit who may reach the panel: every host, only
  some addresses, or no other host (then through an SSH tunnel). The
  firewall enforces it on nftables, ufw and firewalld like SSH access: a
  setting that would lock out your own address is refused, the change rolls
  back after 60 seconds unless confirmed, administrators are notified, and
  `cairn-helper firewall panel-open` opens the panel again from the server's
  console.
- Settings › General can move the panel to another port, typed or random.
  The panel restarts on the new port only; unless the new address is
  confirmed within 2 minutes, it goes back to the old port by itself. Open
  the new port in your cloud provider's security group first.
- The first-run wizard has a firewall step, on by default: it lists the
  ports that stay open (SSH, the panel, and 80 and 443 when a web server is
  chosen or sites exist) and the listening ports that will be closed.
  Finishing the wizard turns the firewall on before the installation starts,
  confirmed over a new connection like on the Firewall page; if that fails
  or is rolled back, the wizard says so and goes on.
- A sign-in from a known browser but from a network the account has not
  signed in from in the last 90 days (the /24 of an IPv4 address, the /64 of
  an IPv6 one) is announced as a warning (security.login_new_network) with
  the address and the network.
- When the server has no time sync service, the host page offers to install
  one: systemd-timesyncd on Debian and Ubuntu, chrony on Rocky, Alma and
  RHEL, from the system's own packages. It starts once installed, and the
  time sync switch can then be used. Installing systemd-timesyncd is refused
  when it would remove another time sync service that is installed (chrony,
  ntpsec, openntpd).
- The SSH page has a Sessions tab with who is signed in over SSH now: the
  user, the address and port they connect from, the terminal (or none, for
  sftp, commands and port forwarding) and since when. Administrators can end
  a session after confirming their identity; the audit log records it. A
  session from your own address, or one your connection to the panel goes
  through (an SSH tunnel), is marked, and ending it warns you first.
- "Open terminal here" in the file manager, in the folder toolbar and in a
  folder's menu, opens a terminal that starts in that folder: as the site's
  owner in a site's folder, and as a user an administrator chooses
  elsewhere. A site owner's terminal starts only inside its site, and no
  terminal starts in a folder its user may not enter.
- SSH sign-ins can be filtered by result, sign-in method and user or source
  address; the filters apply to the whole log, and the list loads 50
  sign-ins at a time.
- The overview and the SSH page point out Match blocks in the SSH server's
  configuration that let password sign-in back in while it is off.
- The overview shows a notice while the firewall is off, with a link to the
  firewall page.
- Signing in from a browser the account has not signed in from before sends
  a warning notification (security.login_new_device) with the address and
  the browser, which notification channels receive at their default minimum
  level. Other sign-ins are still sent at info level.
- Each failed panel sign-in writes one line to cairn-web's log in the system
  journal, `level=WARN msg="sign-in failed" remote=<address>
  reason=<credentials|code|locked> user=<name>`, for tools such as fail2ban.
- The file manager's path bar can be typed into: its edit button, or a click
  on its empty part, turns it into a box for a full path; Enter opens the
  folder (or a file in its folder) in the location it belongs to.
- "Download from URL" takes an optional SHA-256, SHA-1 or MD5 checksum; a
  download that does not match is not saved, and the task log always shows
  the file's SHA-256.
- The terminal's colour scheme menu shows a sample of a prompt, `ls` output
  and an error in the scheme under the pointer or the keyboard focus.

### Changed

- Re-authentication for sensitive operations asks for the authenticator code
  alone when the account has two-step sign-in, and for the password
  otherwise; before, such accounts had to enter both. Recovery codes are
  still not accepted.
- Installations upgraded from an earlier version keep answering at any
  address; the overview recommends an entry address to administrators.
- The firewall page shows when access to the panel is limited, and "Always
  open" and the switch-on dialog say how SSH and the panel are limited.
- The software list shows the installed release of each version, such as
  nginx 1.30.8 rather than 1.30; the full package version is shown on hover.
- SSH access from other hosts has its own tab, Access, on the SSH page.
- The root sign-in choices on the SSH page say they are about root, and the
  password switch says it applies to every user.
- The re-authentication dialog names the two-step code when the account uses
  two-step sign-in.
- The system updates list says that it shows only installed packages with a
  newer version, leaving out the panel's own package and updates the package
  manager holds back; its columns read Current version and New version, and
  an empty list says the system is up to date.
- The sidebar's server card masks the server's addresses until shown with
  its eye button; the choice is remembered in the browser. Copying still
  copies the full address.
- The cloud service settings show "Official (default)" instead of the
  official address, which stays available behind a button.
- When apt cannot resolve the dependencies of an installation, the error
  names the package, the dependency and the version apt was going to
  install.

### Fixed

- Installing a version from a vendor repository when the system has the same
  version line no longer fails with "held broken packages" or mixes builds:
  PHP 8.2 from sury on Debian 12, PHP 8.4 on Debian 13, PHP 8.3 from
  ppa:ondrej/php on Ubuntu 24.04 (8.1 on 22.04), MariaDB 10.6 from the
  MariaDB repository on Ubuntu 22.04, and PostgreSQL from PGDG, whose client
  came from the system. Such a version now takes its packages, the
  extensions added later and its updates from the vendor, while the system's
  version of the same software stays the system's.
- The download estimate when installing software from a repository that is
  not added yet says the size and time are unknown, instead of "about 0 B"
  and "about 1 second"; when other packages are counted, it shows them as a
  lower bound.
- SSH: sign-in through keyboard-interactive and PAM counts as password
  sign-in on the SSH page, in the overview and in the check after turning
  passwords off, which now fails if another file keeps it on. A
  configuration that does not read sshd_config.d gets its own error message.
- After Restart now on the Host page, the panel waits for the server to
  really restart (it compares the boot ID) and shows how long it has been
  waiting. When the same boot still answers after two minutes, it says the
  restart has not happened yet and keeps checking; after ten minutes without
  an answer, it stops waiting and says what to check.
- The switch for automatic security updates stays disabled, showing the new
  value, until the change is done and the page shows the server's state, so
  it can no longer send the same change twice.
- The file manager's path read "/ /boot" on the whole disk; it now reads "/
  boot".
- The actions for selected rows stay at the bottom of the window, above the
  task dock, instead of only after the last row of a long list.
- In the Cairn terminal colours, text on a coloured background (such as `ls`
  marking folders others may write to) is kept at a contrast of at least
  4.5:1; it was 1.09:1 in the light mode.

## [0.1.0-rc.1] - 2026-12-01

### Added

- Installation with one script on Debian 12/13, Ubuntu 22.04/24.04/26.04 and
  Rocky Linux, AlmaLinux and RHEL 9/10, from signed deb and rpm packages.
- Accounts with two-factor authentication, roles, API tokens and an audit
  log of every operation.
- Notifications, official messages and signed online updates with rollback.
- A software catalog with the systems' own packages and the official
  repositories of nginx (nginx.org, stable and mainline), MariaDB, MySQL,
  PostgreSQL and Redis, and PHP from approved repositories. A version
  that comes from several of them on the server lists them all: the
  system's own packages are the default where they have it, and another
  source can be chosen when installing. A source that no longer updates a
  version is marked and needs a confirmation. The recommended version is
  upstream's newest long-term support one; for PHP, the system's own.
  Versions the server cannot install are listed apart with the reason,
  such as no packages for its processor architecture.
- Only one version each of nginx, MariaDB, MySQL, Redis and Valkey is
  installed at a time, and MariaDB and MySQL, or Redis and Valkey, are
  not installed side by side: the other has to be removed first. System
  updates keep a version from a repository that serves several (Redis,
  nginx.org) on that version, and a repository is removed with the last
  version installed from it. Sites and layer-4 proxies work with
  nginx.org's nginx as with the system's.
- Download sources probed at install time. The install sheet shows only
  the sources the chosen version comes from. System software can be
  installed from another source that serves the same files as the
  official one, for that installation only: the server's own package
  sources stay as they are. The download policy can be changed in the
  sheet, and a source check is reused for ten minutes unless you check
  again.
- Web sites: static, PHP, reverse proxy, application sites and layer-4
  proxies.
- TLS certificates from ACME (HTTP-01 and DNS-01) or uploaded, for sites and
  for the panel itself.
- Database management for MariaDB, PostgreSQL and Redis or Valkey.
- A file manager and a web terminal. The terminal colours the output of
  `ls`, `grep`, `diff` and `ip` and the prompt, through a profile script
  that acts only in the panel's terminals; users' own shell files are not
  changed and still win. Each account chooses the terminal's colour
  scheme: Cairn's own, or Solarized, One Half, GitHub, Gruvbox,
  Catppuccin, Tango, xterm, Dracula or Nord with their authors' colours.
- Scheduled tasks, a log browser and backups to local or S3 storage. Logs
  show the colours of program output and highlight error and warning
  lines; copying a log gives the text without colour codes.
- Firewall management on nftables, firewalld or ufw, with automatic rollback
  of a change that locks the administrator out. The rollback holds when
  the browser goes away and when the server restarts before the change is
  confirmed; one that fails is tried again and reported. The installer
  keeps the firewall on only after you confirm from a new SSH connection
  that you can still log in and, with nobody to ask, switches it on only
  when the SSH ports are known for certain.
- SSH settings and authorized keys, and host settings: host name, time,
  swap, system updates and package sources. A change of the SSH port keeps
  the old port open until the new one has been reached from outside. The
  SSH page also generates key pairs (Ed25519, or RSA 4096, with an
  optional passphrase): the public key is authorized for the chosen user
  at once, and the private key is shown once to copy or download. The
  panel does not keep it.
- A random port when moving SSH: a free port from 10000 to 19999 that no
  app, layer-4 proxy, port forward, firewall rule or common service uses,
  and on SELinux one that SSH may use.
- SSH access in the firewall: every host, only some addresses, or no other
  host, so that the server is managed through the panel alone. This server
  itself and trusted addresses can always connect, open connections stay
  up, and the setting follows SSH to another port; the check that lets SSH
  through after it moved outside the panel never opens it again. On
  firewalld the limit also holds against the zones' own SSH service; on
  ufw it is refused, with the rules named, while rules added outside the
  panel let SSH in. Like the other firewall changes, a new setting is
  rolled back unless the panel can still be reached over a new
  connection; it needs the firewall on and a re-authentication, is
  audited, and every administrator is notified once it is kept.
  `cairn-helper firewall ssh-open` opens SSH again from the server's
  console, and installing the panel again opens it too.
- Support for SELinux in enforcing mode on Enterprise Linux.
- English and Simplified Chinese interfaces.
- Light, dark and system colour schemes, saved with each account; a menu
  grouped into apps, operations, security and system, with "Search or jump
  to" (Ctrl K / ⌘K).
- An overview of the server: resources, sites, services and whether they
  run, recent tasks and security checks, with notices for system updates,
  expiring certificates and failed backups.
- Sites and certificates in tables with tabs by type; each site shows the
  days left on its certificate and its last backup, and opens its settings
  in a side panel. Long tasks are followed in a corner of the screen.
- PHP extensions installed and removed from the panel for each PHP version,
  showing which are loaded and which are built in. Removing one never
  removes other packages with it.
- Configuration files of nginx, PHP, MariaDB, MySQL, PostgreSQL, Redis and
  Valkey edited in the panel. Each change is checked before it applies, and
  the previous file comes back if the check fails or the service does not
  start with the new one. The last ten versions are kept. Servers with
  `root_access = "never"` show the files read-only.
- Starting, stopping, restarting and reloading the services of installed
  software.
- Software, databases, backups and scheduled tasks in tables with side
  panels. Installing shows the exact versions and every step before it
  starts. Each installed version keeps its services, versions, extensions,
  configuration files and logs in one place. Databases show their size and
  last backup.
- Saved commands on the Terminal page, kept with each account, to paste
  into the open terminal or run in it.
- The Logs page shows the system journal, the logs of each site and SSH
  sign-ins in tabs. Journal filters stay in the address, and the software
  and site panels link to them.
- Files in a table with tabs for site directories, the backup directory
  and the trash, actions for the selected entries, and an editor that asks
  before unsaved changes are lost. The file editor and the terminal follow
  the light or dark scheme.
- Port forwards in the firewall: connections addressed to the server on
  one of its ports go on to another of its ports or to a port of another
  IPv4 host, on nftables, ufw and firewalld, with the same 60-second
  rollback as the other firewall changes. Blocked addresses and deny rules
  hold for forwards too, and traffic the server routes for others or its
  containers' own connections are never redirected. Forwarding to another
  host switches IPv4 forwarding on while it is needed, and the server then
  routes nothing else for its neighbors, while container and VM networks
  keep working; forwarding that was already on is left to you.
- Firewall and SSH port changes show a banner with their steps and the
  time left, and a firewall change can be rolled back at once. Settings
  are grouped in a side menu with an Appearance page for the colour scheme
  and language. The sidebar shows the server's address.
- The audit log filters by result and time range, and the jobs list by
  status and kind, over the whole history rather than the loaded page.
- The interface works with the keyboard and with screen readers on every
  page, and on tablets and phones.
- Roles keep root-level work for administrators: editing the configuration
  files of services, the backup directory and the whole disk in the file
  manager (where reading, downloading and every change need a recent
  re-authentication, as changing backup plans does, so API tokens only
  list names there), terminals and shell tasks as users other than
  site owners and the logs of such tasks, and layer-4 proxies to the
  server itself or to host names. Read-only accounts do not see app
  environment values, task scripts or Redis values.
- Signing in from a browser that signed in before keeps working while
  someone guesses the account's password elsewhere; repeated failures for
  an account otherwise lock it for up to 15 minutes. API tokens cannot
  change the password, sessions, tokens or two-step sign-in, and terminals
  end with the session that opened them or when the account changes.
- Fetching a file from a URL refuses addresses on the server, the local
  network and cloud metadata services; backup storages, URL tasks and ACME
  servers refuse cloud metadata addresses.
- Sites are kept apart: web servers do not follow a site's links to files
  of other owners, so one site cannot serve another's files, and sites on
  the same PHP version cannot read each other's scripts through the shared
  OPcache. The web server cannot read the files of reverse proxy and app
  sites at all. A switch serves the links between a site's own owner and
  runtime user (Laravel's public/storage, for example): the panel hands
  each such link to the right one whenever the site is saved.
- Installing the package by hand prints how to get the one-time setup link
  (`sudo cairn setup-link`) rather than the link itself, which would stay
  in the package manager's logs. The online installer prints the link.
- Database users the panel did not create keep their privileges: the
  panel only sets their password.
- A site, layer-4 proxy or scheduled task whose change was cut off by a
  restart of the panel shows as failed and can be saved again.
- Removing the package keeps the configuration and the data and says where
  they are. `apt purge cairn` deletes them but keeps the local backups and
  database dumps in `/var/lib/cairn/backups`, which may be the only copy;
  `CAIRN_PURGE_BACKUPS=1` deletes those too. The README lists what each
  way of uninstalling leaves behind.
- A version whose upstream support has ended is marked "End of life" and
  is never the recommended one. It can still be installed after a warning;
  an API client has to acknowledge it with `acceptEndOfLife`. Versions the
  distribution itself maintains do not count as ended. One that is
  installed can still be started, configured, used by sites and
  uninstalled.
- Re-authentication before sensitive operations can be turned off in the
  panel settings and in the first-run wizard; it is on by default.
  Turning it off asks for the password, every change is recorded in the
  audit log, and API tokens stay refused on those operations either way.
  Completing the first-run setup counts as a fresh re-authentication.
- The first-run wizard's presets are starting points. They add their
  software to one list where each row can be removed, given another
  version or swapped for its alternative, such as Valkey for Redis, and
  any other software can be added from the catalog.
- The file manager and directory backups never follow a site's links into
  another site or into the system, also when a link appears while a task
  runs. A folder replaced by a copy, a move or a restore from the trash
  goes to the trash rather than being deleted. Uploaded files get the
  SELinux label of a file made in the folder they go to, as saved ones
  do, not that of the panel's own folder.
- Restoring a backup checks the whole backup before it writes anything,
  and replaces each file only once its new content is complete. A restore
  into a site's folder gives the files to that site's owner and runtime
  user. Folders with spaces, dots, dashes or non-ASCII characters in their
  path can be backed up like any other, and retention never deletes the
  backup a run has just made.
- A session is more than its cookie. Browsers send a host's cookies to
  every port of it, so the page also holds a key that only the panel's own
  address can read, and nothing accepts the cookie without it: a website
  on the panel's host name cannot use an administrator's session.
  Terminals and downloads use one-time tickets, websites never receive
  the panel's cookies, and the panel warns when a site shares its host
  name. A new tab signs in through a tab that is already open.
- An online update keeps a copy of the panel's database and waits for the
  new version to start and answer; when it does not, the previous version
  and its database are put back. An update cut short by a restart or a
  power cut shows as interrupted, with a way to try again, and the panel
  refuses to start on a database that a newer version already migrated.
  Releases are built and tested apart from the step that signs and
  publishes them, which needs an approval.
- Files the panel writes for the system, such as `/etc/fstab`, SSH
  settings, authorized keys and the firewall's rules, are on disk before
  they replace the old ones, so a power cut cannot leave them empty.
- The panel serves its self-signed certificate, and says why, when the
  certificate set for it does not load, and takes only certificates
  browsers accept from a server (RSA from 2048 bits, P-256, P-384) that
  are valid now. `sudo cairn reset-panel-cert` goes back to the
  self-signed one.
- The firewall shows as off when ufw or firewalld was switched off
  outside the panel, and the panel never switches its own nftables rules
  back on without the rollback window. When the panel's record of the
  firewall is lost, it leaves the running firewall as it is and says so
  until an administrator switches it on again. SSH moved to another port
  outside the panel (a port set on ssh.socket, a Port line edited by
  hand) is let through the firewall within a minute, without closing the
  ports open before, and recorded in the audit log; the firewall page
  says so until then. Only SSH servers running as root count. Cancelling
  or finishing a change of the SSH port closes the port it gives up also
  when its Port line was taken out by hand.
- SSH changes and key removals are refused when nobody could log in
  afterwards, judged by the SSH server's actual configuration and by
  which passwords are usable. The SSH sign-in history and its
  notifications take only what the SSH server's own service wrote.
- Sign-in records stay clean: impossible user names fail like wrong
  passwords, tried names are recorded shortened, the first-run setup is
  rate-limited, lockout notices come once per address, and a failed
  sign-in is recorded even when the client hangs up. A request that does
  not send its body within 30 seconds is dropped (uploads excepted).
  Downloads from a URL keep only scheme, host and path in the audit, jobs
  and logs, URL tasks log only scheme and host, and the audit masks
  values named like passwords, tokens or secrets.
- Removing software removes the whole server, not only a metapackage
  (MySQL from Ubuntu or Oracle, MariaDB 10.6 on Ubuntu 22.04, the
  system's nginx), and checks that its service is gone. MariaDB and MySQL
  are not installed on a data directory that a newer version or the other
  product left. Long package transactions are not cut off, one left
  unfinished is completed first, and the server is not
  restarted while the package manager is busy. A task that waits for
  another package manager transaction shows as queued and says in its
  log which one it waits for. Source addresses are shown without the
  user name and password in them.
- Database users the panel did not create are changed and removed by
  administrators only, and the panel never acts on an account with more
  than single-database rights. A restore first keeps a copy of the
  database, MySQL dumps restore whichever user made them, a failed MySQL
  restore goes back to the copy, and PostgreSQL restores are one
  transaction. Remote access to MySQL works on Ubuntu and is checked
  after the restart. Creating a user with grants or for other hosts,
  listing Redis keys and reading Redis values ask for the password again;
  read-only accounts see how many keys each Redis database holds.
  Right after it installs MariaDB or MySQL, the panel drops the
  anonymous accounts the packages made (those of MariaDB's own
  repository for Enterprise Linux do), which kept users for any host
  from signing in on the server itself; the Databases page points out
  anonymous accounts on a server the panel did not install.
- Each PHP version has its own socket for a site, so moving a site to
  another version does not stop PHP for the sites already on it. Site
  and layer-4 proxy logs keep being written after the daily rotation.
  Layer-4 proxies set up without the firewall permission cannot forward
  to the server's own addresses or to cloud metadata services, and an
  app can listen only on its own port, which other sites cannot take
  while it restarts. systemd enforces this only when built with its
  BPF framework (not on Debian 12, Ubuntu 22.04 and 24.04, EL 9) and
  drops it from a running service at a configuration reload, so an
  nftables table of the panel's own, in force with the firewall on or
  off, refuses connections to an app's port unless the app takes them
  (the package depends on nftables for it); the app's page says when
  it is not in force. The same table keeps the panel's own port to the
  panel while it restarts, as for an online update, so that no site's
  code can pose as it; the overview says whether it does.
- Extracting an archive never leaves files writable by group or others,
  and a move to another file system keeps whatever it could not copy
  intact where it was. Closing a terminal ends its shell, also one that
  ignores the hang-up, and a terminal stops after 13 hours at the latest.
- Reading the whole system journal needs the `logs.system` permission,
  held by administrators; `logs.read` covers the panel, the
  installed software, app sites and tasks that do not run as root.
