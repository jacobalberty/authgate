# Squidgate + Docker — Intercept-Proxy Quick-Start

A guide to running **squidgate** with an intercepting Squid proxy for NetBird peers. The peer's NetBird group decides its policy:

| Group               | Client capabilities |
|---------------------|---------------------|
| **internet-block**  | No web access |
| **internet-filter** | Only allow-listed sites, and no downloads with dangerous extensions over plain HTTP |
| **internet-open**   | Any website |

Peers in none of these groups have no web access. If a peer is in more than one, **internet-block** wins over **internet-open**, which wins over **internet-filter**.

Everything here is in [`examples/intercept`](https://github.com/jacobalberty/authgate/tree/main/examples/intercept).

---

## 1  How it works

NetBird routes the peers' internet traffic to this host, the *exit node*. Three containers share one network namespace:

- **netns** redirects TCP port 80 and 443 from the NetBird interface to Squid, and drops everything else peers try to route through it.
- **squid** asks `squidgate` for the peer's group and applies the policy. HTTPS is not decrypted; Squid only reads the server name (SNI).
- **netbird** is the NetBird agent.

Because everything else is dropped:

- **QUIC (HTTP/3)** does not work, and browsers fall back to HTTPS over TCP.
- **IPv6** internet traffic is blocked, and clients fall back to IPv4.
- **DNS** servers that peers reach *through the exit node* must be listed in `DNS_SERVERS` (see step 4). Without that, peers using, say, `1.1.1.1` cannot resolve names.
- Other protocols, such as SSH to the internet, do not work through this exit node.

---

## 2  Layout

```
examples/intercept/
├── compose.yaml
├── .env                       # you create this
├── netns/
│   ├── Dockerfile             # container with iptables
│   └── intercept-rules.sh     # redirects web traffic, drops the rest
├── squid/
│   ├── conf/squid.conf
│   ├── policies/
│   │   ├── allowlist.txt      # domains allowed for internet-filter
│   │   └── dangerous_ext.txt  # regex of file extensions to block
│   ├── ssl/ca.pem             # you create this: CA certificate and key
│   ├── spool/                 # Squid state, including the certificate DB
│   └── log/                   # access.log, cache.log
└── squidgate/
    ├── squidgate              # you create this: the binary
    └── squidgate.json         # you create this: NetBird API config
```

Run the remaining steps from `examples/intercept`.

---

## 3  Add the squidgate binary and its config

Download a binary from the [releases](https://github.com/jacobalberty/authgate/releases), or build it. Squid runs it inside a Linux container:

```bash
mkdir -p squidgate
(cd ../.. && CGO_ENABLED=0 GOOS=linux go build -o examples/intercept/squidgate/squidgate ./cmd/squidgate)
```

Create `squidgate/squidgate.json` as described in the [squidgate documentation](../squidgate.md#configuration), including `"concurrency": true`. Helpers run as the container's `proxy` user (uid 13), so let only that user read it:

```bash
sudo chown 13:13 squidgate/squidgate.json
sudo chmod 400 squidgate/squidgate.json
```

---

## 4  Create `.env`

```bash
# Setup key for the NetBird agent. This is not the API token from step 3.
NB_SETUP_KEY=YOUR_SETUP_KEY
# DNS servers that peers reach through this exit node, space separated
DNS_SERVERS=
```

---

## 5  Create the CA and Squid's directories

Squid needs a CA certificate to show its error page when it denies an HTTPS request. Unless you install the CA on clients, they see a certificate warning instead.

```bash
mkdir -p squid/ssl squid/spool squid/log
openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=Squid CA" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,cRLSign" \
  -keyout key.pem -out cert.pem
(umask 077 && cat cert.pem key.pem > squid/ssl/ca.pem)
rm key.pem    # keep cert.pem if you want to install it on clients
```

Anyone with `ca.pem` can impersonate any website to clients that trust it. Keep it private.

```bash
docker run --rm -v "$PWD/squid:/q" --entrypoint sh ghcr.io/jacobalberty/squid-docker:v6.12 -c \
  '/usr/lib/squid/security_file_certgen -c -s /q/spool/ssl_db -M 8MB && chown -R proxy:proxy /q/spool /q/log'
```

---

## 6  Launch and set up the exit node

```bash
docker compose up -d
```

1. In the NetBird UI, go to **Peers**.
2. Click the **⋮ menu** next to the new peer and select **Set Up Exit Node**.
3. Choose or create a **Distribution Group**, then add peers to it.
4. Make sure an access policy lets those peers reach the exit node. Redirected traffic arrives on TCP ports 3129 and 3130.

---

## 7  Check that it works

From a peer in **internet-filter**:

```bash
curl -I https://www.debian.org    # allow-listed: works
curl -I https://example.com       # fails
```

Both requests must appear in `squid/log/access.log` with the peer's NetBird IP. **If they don't, the traffic is not being intercepted.** Check that NetBird's interface in the container really is `wt0`, and set `CAP_IFACE` in `compose.yaml` if it isn't.

After changing a policy file:

```bash
docker compose exec squid squid -k reconfigure -f /conf/squid.conf
```

---

## 8  Limits

- With HTTPS, Squid relies on the server name the client sends. A modified client can send an allow-listed name to some other server. The filter policy keeps ordinary software in bounds; it does not contain a determined user.
- `dangerous_ext.txt` only applies to plain HTTP, because the path of an HTTPS request is encrypted. To cover HTTPS you need `ssl_bump bump all`, with the CA installed on every client.
- Do not use the squidgate ACLs in `ssl_bump` rules. If a lookup fails there, Squid lets the connection through. In `http_access` it is denied.
