# squidgate

> Documentation for the `squidgate` integration (see `docs/squidgate.md`).

A Squid external‑ACL helper in Go that checks user access with NetBird’s Zero Trust VPN by verifying peer IP and group membership. It returns `OK`, `ERR` or `BH` for ACL enforcement (see [Replies](#replies)).

## Install

Prebuilt binaries for Linux, FreeBSD and macOS (amd64/arm64) are attached to each [GitHub release](https://github.com/jacobalberty/authgate/releases), along with a `checksums.txt` file.

## Build

Requires the Go version in [`go.mod`](../go.mod) or newer.

```bash
cd cmd/squidgate
go build -o squidgate
```

## Configuration

1. Create a JSON config file named `squidgate.json` in the current directory (defaults to this if no path is passed), or supply a custom file path:

   ```json
   {
     "root_endpoint": "https://api.netbird.io",
     "token": "YOUR_SERVICE_TOKEN",
     "concurrency": 100,
     "ttl": "30s"
   }
   ```

   `root_endpoint` must use `https://`, except on this host (`localhost` or a loopback address). To send the token over plain HTTP anyway, for example inside a private container network, add `"allow_insecure_http": true`.

   | Setting | Default | Meaning |
   |---------|---------|---------|
   | `root_endpoint` | required | URL of the NetBird management API |
   | `token` | required | API token |
   | `concurrency` | `0` | Must equal `concurrency=` in `external_acl_type`, or `0` if that is not set |
   | `ttl` | `"30s"` | How long peer data may be used, at least `"10s"`, see [Caching](#caching) |
   | `allow_insecure_http` | `false` | Allow plain HTTP, see below |

   **The token must be able to read all peers and all groups.** Create a NetBird service user with the **Auditor** role and use its token: that role can read everything and change nothing. A token of a regular user only sees that user's own peers, and every request gets `BH`.

   To check a token, make sure that this lists all your peers with their groups:

   ```bash
   curl -H "Authorization: Token YOUR_SERVICE_TOKEN" https://api.netbird.io/api/peers
   ```

   The token can be used to call the NetBird API, so make the file readable only by the user Squid runs helpers as.

2. Ensure `squidgate` is executable and in your PATH.
3. In your `squid.conf`, configure the external helper, passing the config file as its sole argument:

   ```conf
   external_acl_type group_acl ttl=5 concurrency=100 children-max=1 children-startup=1 %DATA %SRC /usr/local/bin/squidgate /path/to/squidgate.json

   # Define VPN groups
   acl allow_internet external group_acl allow-internet
   acl admin          external group_acl admin

   # Define a blocklist for allow-internet users
   acl blocklist dstdomain "/etc/squid/blocklist.txt"

   # Access rules:
   # 1) Admins get full access
   http_access allow admin

   # 2) allow_internet users get all except blocklist
   http_access deny blocklist allow_internet
   http_access allow allow_internet

   # 3) Deny all others
   http_access deny all
   ```

   Squid splits ACL arguments on spaces, and by default reads a quoted argument as the name of a file. To use a group whose name contains a space, turn on quoted values around that line:

   ```conf
   configuration_includes_quoted_values on
   acl contractors external group_acl "External Contractors"
   configuration_includes_quoted_values off
   ```

## Caching

`squidgate` loads all peers when it starts and answers from memory. A lookup that finds the data older than half of `ttl` starts a refresh in the background. Data older than `ttl` is never used: the lookup waits for fresh data, and gets `BH` if there is none. While Squid sends no lookups, no API calls are made.

A change in NetBird, such as removing a peer from a group, therefore takes effect after at most the `ttl` in `squidgate.json` plus the `ttl=` in `squid.conf`. With the values above that is 35 seconds.

| To | Change |
|----|--------|
| Apply changes in NetBird sooner | Lower both |
| Make fewer NetBird API calls, or load a very large account less often | Raise `ttl` in `squidgate.json` |
| Send fewer lookups from Squid to `squidgate` | Raise `ttl=` in `squid.conf`. Lookups are cheap, so this rarely matters |

Each helper process loads its own copy. `concurrency=` lets one process answer everything, so keep `children-max=1`. `children-startup=1` loads the peers before the first request. A process makes at most three API calls per `ttl`, so 6 per minute with the default. That is also NetBird's default API rate limit, if enabled. A lower `ttl` or more processes can exceed it.

To turn on `concurrency`, change `squid.conf` and `squidgate.json` together. If only one of them is changed, every lookup gets `BH` and access is denied.

## Replies

| Reply | Meaning |
|-------|---------|
| `OK`  | The peer with this IP is in the group. |
| `ERR` | The lookup succeeded and the peer is not in the group, or no peer has this IP. |
| `BH`  | The request could not be evaluated. Squid does not cache this, and stops evaluating the rules without allowing the request. |

`BH` is returned when the NetBird API fails or takes longer than 10 seconds and no recent data is left, when the request is malformed, when the peer is awaiting approval or its login has expired, when NetBird returns the peer without any groups, and for every request when NetBird returns no peers with groups at all. The last two usually mean that the token is not allowed to read all peers and groups. The reason is written to stderr, which Squid puts in `cache.log`.

## Advanced Usage

- **Intercept Proxy Setup**: End-to-end guide combining `squidgate` with an intercepting Squid proxy under NetBird — see [Intercept-Proxy Quick-Start guide](squidgate/intercept.md).

## License

BSD 3-Clause License © Jacob Alberty
