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
     "concurrency": true
   }
   ```

   `root_endpoint` must use `https://`, except on this host (`localhost` or a loopback address). To send the token over plain HTTP anyway, for example inside a private container network, add `"allow_insecure_http": true`.

   `concurrency` must be `true` exactly if `external_acl_type` sets `concurrency=`, as in the example below. It defaults to `false`.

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

`squidgate` loads all peers when it starts and answers from memory. A lookup that finds the data older than `refresh_interval` (default `"15s"`, at least `"5s"`) starts a refresh in the background. Data older than twice that is never used: the lookup waits for fresh data, and gets `BH` if there is none. While Squid sends no lookups, no API calls are made.

A change in NetBird, such as removing a peer from a group, therefore takes effect after at most twice the `refresh_interval` plus Squid's `ttl`. With the values above that is 35 seconds.

Each helper process loads its own copy. `concurrency=` lets one process answer everything, so keep `children-max=1`. `children-startup=1` loads the peers before the first request. If NetBird's API rate limit is enabled, its default of 6 requests per minute is enough for one process, but not for several.

To upgrade from a version without `concurrency`, change `squid.conf` and `squidgate.json` together. If only one of them is changed, every lookup gets `BH` and access is denied.

## Replies

| Reply | Meaning |
|-------|---------|
| `OK`  | The peer with this IP is in the group. |
| `ERR` | The lookup succeeded and the peer is not in the group, or no peer has this IP. |
| `BH`  | The request could not be evaluated. Squid does not cache this, and stops evaluating the rules without allowing the request. |

`BH` is returned when the NetBird API fails or takes longer than 10 seconds and no recent data is left, when the request is malformed, when the peer is awaiting approval or its login has expired, and when NetBird returns the peer without any groups. The last one usually means that the token is not allowed to read groups. The reason is written to stderr, which Squid puts in `cache.log`.

## Advanced Usage

- **Intercept Proxy Setup**: End-to-end guide combining `squidgate` with an intercepting Squid proxy under NetBird — see [Intercept-Proxy Quick-Start guide](squidgate/intercept.md).

## License

BSD 3-Clause License © Jacob Alberty
