# trecta-server VPS Deployment Runbook

Production packaging and deployment guide for `trecta-server` in **VPS** mode (`vless-reality`, `trojan`, `ss2022`, `https-proxy`, `mixed`).

---

## 1. Quickstart: Keys & Initial Config

Generate a REALITY X25519 keypair, UUID, and ShortID:

```bash
trecta-server keygen reality
```

Initialize a VPS server configuration (`trecta-server.yaml`):

```bash
# Full VPS bundle (:443 VLESS+REALITY, :8443 Trojan, :8388 SS2022)
trecta-server server init --mode vps --host your-vps-ip-or-domain

# Or pick a single listener preset:
trecta-server server init --mode vps --preset reality --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset trojan --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset ss2022 --host your-vps-ip-or-domain
trecta-server server init --mode vps --preset https-proxy --listen :8443
trecta-server server init --mode vps --preset mixed --listen :1080
```

Validate configuration before starting:

```bash
trecta-server validate --config trecta-server.yaml
```

---

## 2. Docker Compose

Place your generated `trecta-server.yaml` in `deploy/` (next to `docker-compose.yml`).

```bash
cd deploy
docker compose --profile vps up -d --build
```

- Runs `trecta-vps` (`trecta-server`) with a read-only rootfs, dropped capabilities (`ALL`), and `CAP_NET_BIND_SERVICE` only.
- Admin/health HTTP API (`:9091`) is not published externally.

---

## 3. Systemd Installation (Bare-Metal / VM)

Create the unprivileged `trecta` service account and install the binary and config:

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin trecta
sudo install -m 0755 trecta-server /usr/local/bin/trecta-server
sudo install -d -m 0750 -o root -g trecta /etc/trecta
sudo install -m 0640 -o root -g trecta trecta-server.yaml /etc/trecta/trecta-server.yaml
```

Optional environment secrets (`/etc/trecta/trecta.env`, mode `0600` or `0640` owned by `root:trecta`):

```ini
TRECTA_ADMIN_TOKEN=replace-with-strong-token
```

Install and enable the hardened unit (uses `CAP_NET_BIND_SERVICE` so `trecta-server` binds `:443` without `root`):

```bash
sudo install -m 0644 deploy/trecta-server.service /etc/systemd/system/trecta-server.service
sudo systemctl daemon-reload
sudo systemctl enable --now trecta-server
sudo systemctl status trecta-server
```

---

## 4. Linux Kernel Tuning (BBR & Socket Buffers)

Apply recommended TCP/UDP throughput and file-descriptor settings in `/etc/sysctl.d/99-trecta.conf`:

```ini
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr

net.core.rmem_max = 16777216
net.core.wmem_max = 16777216
net.ipv4.tcp_rmem = 4096 87380 16777216
net.ipv4.tcp_wmem = 4096 65536 16777216

fs.file-max = 2097152
```

Reload sysctl:

```bash
sudo sysctl --system
```

---

## 5. Production Security Checklist

- **Admin API isolation**: Keep `--admin` bound to loopback (`127.0.0.1:9091`, the default). If you must expose it beyond loopback, set `TRECTA_ADMIN_TOKEN` (sent as `X-Trecta-Token` or `Authorization: Bearer`) or enforce mTLS / reverse-proxy auth.
- **SSRF protection**: Ensure `ssrf.deny_private_networks: true` is enabled in `trecta-server.yaml` to block access to loopback, RFC 1918 ranges, and cloud metadata endpoints (`169.254.169.254`).
- **Least privilege**: Run as non-root (`nonroot` in distroless Docker, `User=trecta` in systemd) with `NoNewPrivileges=true` and only `CAP_NET_BIND_SERVICE` when binding port `443`.
- **Secrets hygiene**: Never commit `trecta-server.yaml` private keys or `TRECTA_ADMIN_TOKEN` to version control.
