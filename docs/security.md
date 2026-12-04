# Security

English | [简体中文](security.zh-CN.md)

How Cairn protects the server and the panel, and the settings that go with it. The [README](../README.md#security) has the short version; the [lost-access table](../README.md#quick-start) lists the console commands that get you back in.

- [Intrusion prevention](#intrusion-prevention)
- [The hidden panel](#the-hidden-panel)
- [The panel behind nginx or Cloudflare](#the-panel-behind-nginx-or-cloudflare)
- [Tunnel mode: the panel on this machine only](#tunnel-mode-the-panel-on-this-machine-only)
- [Sign-in policies](#sign-in-policies)
- [The security check-up](#the-security-check-up)

## Intrusion prevention

Intrusion prevention blocks an address that keeps failing to sign in, at the network level, for a while. It is under **Firewall › Intrusion prevention**.

**What counts as a failure.** It reads the system journal (it works on systems without `/var/log/auth.log`) and counts, per address:

- **SSH**: a wrong password (or keyboard-interactive answer), a user that does not exist, a user the SSH configuration does not allow, too many attempts in one connection. Only lines that sshd's own service wrote are read: another program cannot forge them. A failed public key does **not** count, since a client with several keys in its agent fails with each before the right one. A successful sign-in clears nothing.
- **The panel**: a wrong password or two-step code, a wrong Basic Auth password, a refused API token, and sign-ins refused while the address is already made to wait.
- **Guesses at the entry address**: requests that did not come through the [entry address](#the-hidden-panel) and that someone made on purpose (not what other web pages, an open panel tab, the favicon or link prefetching make a browser send, and not from addresses an administrator worked from in the last 7 days). Load balancers and monitors that check the panel's port without the entry address count too: list them as trusted proxies or never to be blocked.

**What happens.** A new installation has it on: 5 failures within 10 minutes block the address for an hour (20 within 10 minutes for entry guesses). Each further block of the same address lasts twice as long as the one before, up to 7 days; an address with no block for 7 days starts over. By default only the ports of the service that was attacked are closed (SSH's ports for SSH failures, the panel's port for the panel's), so that one person's typing mistakes do not cut a whole office off the websites; each source can block every port instead, and each has its own threshold, window and block time (or permanent). IPv6 addresses are counted and blocked by /64. An installation upgraded from a version without intrusion prevention has it off until you switch it on.

**Where it lives.** A small service of its own, `cairn-guard.service`, which may do nothing but read the journal and change one nftables table, `inet cairn_guard`. The table is separate from the firewall: it works the same with nftables, firewalld or ufw, and with the panel's firewall switched off. Blocks are kept through restarts of the service, reloads of `nftables.service` and reboots, with the time they had left. Stopping the service lifts every block.

**Never blocked:**

- loopback, and the addresses on the list of those never blocked (the installer puts there the address of the SSH client it ran from; the page shows where each entry came from);
- the firewall's trusted addresses;
- an administrator signed in to the panel: for 30 minutes after their last request their address reaches the panel's port whatever it is blocked in, and their failed panel sign-ins do not count. This covers the panel's port only: their SSH failures count like anyone's;
- trusted proxies, on the panel's port (see [below](#the-panel-behind-nginx-or-cloudflare)).

Private networks are not exempt by default: a compromised machine inside your network guessing passwords is what this is for. Add them to the list if you need to.

**From the console**, as root:

| Command | Does |
|---|---|
| `sudo cairn guard` | whether it is on, and the addresses blocked, where and until when |
| `sudo cairn guard unban ADDRESS` | lifts every block of one address (`--all`: of every address) |
| `sudo cairn guard off` | switches intrusion prevention off: the service stops and every block is lifted. Switch it on again in the panel |

The page also lists the history of blocks, lets you block an address by hand (on every port), and turn a block into a permanent blocked address of the firewall. New blocks can be sent as notifications (Settings › Notifications, events `security.ban` and `security.ban_repeat`); a guard that stopped working sends `security.guard_down`. Changes of the settings and the list, unblocks and manual blocks are recorded in the audit log; automatic blocks are in the history, not the audit log.

## The hidden panel

A new installation hides the panel behind a random entry address, `https://<server>:<port>/<entry>`. A request that did not open it first gets, whatever it asks for, the answer chosen under **Settings › Security**:

- **nginx** (the default): the 404 page of an nginx with no site configured, with nginx's headers and none of the panel's;
- **plain**: Go's minimal `404 page not found`;
- **close**: no answer at all, the connection is closed.

Plain HTTP sent to the panel's HTTPS port is closed without an answer, the sign-in page names neither the software nor its version, and a self-signed certificate made by 0.3.0-beta.1 or later covers only the name or address you give it.

What still tells a careful scanner that something is there, and in part that it is a Go program:

- the TLS handshake is Go's, and HTTP/2's settings and header order are Go's;
- a malformed HTTP/1.x request is answered by Go's HTTP server before anything of the panel sees it (Go's text, no `Server: nginx`);
- every method gets the 404, where nginx answers some with 400 or 405, and pipelined requests are not supported;
- an installation upgraded from an older version keeps its older self-signed certificate, which names `localhost` and the loopback addresses (`sudo cairn reset-panel-cert` makes a new one);
- a request to `/api/` with a bearer token is looked up before the 404, which takes measurably longer;
- a TLS server answering on a random high port is itself a hint.

The aim is that the panel cannot be recognised as a panel, or as Cairn, from outside; it is not hidden that some Go program answers. To keep scanners away from the port altogether, limit who may reach it (**Firewall › Panel access**) or use [tunnel mode](#tunnel-mode-the-panel-on-this-machine-only).

## The panel behind nginx or Cloudflare

Behind a reverse proxy or a CDN every request comes from the proxy's address, and the throttling of sign-ins, the addresses allowed for API tokens, the new-device notices, the audit log and intrusion prevention would all see the proxy. Tell the panel which proxies to believe, under **Settings › Security**:

- **Trusted proxies**: the addresses or networks of the proxies in front of the panel. Only requests from them may name the client's address in a header; with none listed no header is read.
- **Client address header**: the header in which they name it. **`X-Forwarded-For`** is the safe choice: list *every* proxy of the chain, and the panel takes the first address from the right that is not one of them. `X-Real-IP`, `CF-Connecting-IP` and `True-Client-IP` hold a single value: choose one only if your proxy sets it itself on every request, overwriting what the client sent, or anyone can claim any address.

What the proxy must do:

- pass the `Host` header the browser sent, unchanged;
- add the client's address to `X-Forwarded-For` (nginx: `$proxy_add_x_forwarded_for`);
- pass WebSocket upgrades (the terminal uses them).

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
server {
    # listen, server_name and the certificate of your site
    location / {
        proxy_pass https://127.0.0.1:PANEL_PORT;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
    }
}
```

The setting is only safe if nobody can reach the panel's port without going through the proxy: limit the port to the proxy's addresses in **Firewall › Panel access** (with nginx on the same server, the panel can also [listen on this machine only](#tunnel-mode-the-panel-on-this-machine-only)). The page shows the address the panel sees for you before and after a change, so that a wrong setting shows at once.

**Cloudflare in front of nginx on the same server**, in front of the panel: choose `X-Forwarded-For` and list `127.0.0.1`, `::1` and [Cloudflare's IP ranges](https://www.cloudflare.com/ips/). Cloudflare puts the client's address into `X-Forwarded-For`, nginx adds Cloudflare's, and the panel skips both.

With trusted proxies, intrusion prevention cannot block the client at the network level (it would block the proxy, and everyone behind it): the panel itself turns away clients that intrusion prevention blocked. Trusted proxies always reach the panel's port; they are still blocked on SSH like anyone.

## Tunnel mode: the panel on this machine only

Under **Settings › General › Listen on this machine only** the panel can listen on `127.0.0.1` and `::1` only: its port does not exist for other hosts, whether the firewall is on or not. You reach it through an SSH tunnel from your computer:

```sh
ssh -N -L PANEL_PORT:127.0.0.1:PANEL_PORT USER@SERVER
```

and open `https://localhost:PANEL_PORT/<entry>` while the tunnel is open. The page gives the exact command and address. Before you switch, open the tunnel and sign in through it in another tab: the switch must be confirmed from there within two minutes, or it is undone by itself. For a self-signed certificate, regenerate the panel certificate for `localhost` (the dialog fills it in when opened through the tunnel).

In this mode SSH is the way in, so it carries the protection: intrusion prevention still blocks SSH attacks, while the client of an open tunnel to the panel is not blocked on SSH; firewall changes that would cut the SSH sessions carrying such tunnels are refused.

The ways back:

- switch back to all addresses on the same page (confirmed from another host);
- on the server's console: `sudo cairn panel-listen all`.

## Sign-in policies

Under **Settings › Security**, every value with its default and a reset, each change asking you to confirm your identity and recorded in the audit log: **required two-step verification** (off, for administrators, or for everyone; accounts without it get a grace period, 7 days by default, then can do nothing but set it up; the last administrator is never locked out), the **lowest TLS version** (1.2 or 1.3), session timeouts and how long a re-authentication lasts, the **sign-in throttle** (free attempts, first and longest waits per address and per user name), **API tokens** (longest and default validity, unused tokens switched off after a number of days) and the **minimum password length**. A setting that locks you out is undone from the console with `sudo cairn security defaults` (one key, or all of them).

## The security check-up

On the overview and at the top of **Settings › Security**, the check-up lists what the panel shows to the outside, item by item, with a link to where each is changed; it changes nothing by itself: who can reach the panel's port, administrators without two-step verification, the entry address, the panel's certificate, API tokens that never expire or went unused, intrusion prevention, SSH (password and root sign-in), a reverse proxy that is not listed as trusted, Basic Auth and re-authentication for sensitive operations.
