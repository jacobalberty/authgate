# Architecture

How the code is organized, for people who want to change it. To use `squidgate`, see its [documentation](squidgate.md).

## Packages

| Package | Job | Knows about |
|---------|-----|-------------|
| `cmd/squidgate` | Reads the config, connects the parts, and speaks Squid's helper protocol | Squid |
| `internal/membership` | Answers "is the peer with this IP in this group?" from a copy of all peers in memory | Which peers can be relied on, when to refresh |
| `internal/netbird` | Gets the peers from the NetBird API | HTTP |

`internal/` has nothing specific to Squid, so another integration can use both packages from its own `cmd/<integration>`.

## Path of a request

```
Squid ──"7 My%20Group 100.64.0.1"──▶ helper.serve
                                        │ parseRequest            protocol.go
                                        ▼
                                     Directory.Lookup             directory.go
                                        │ answer known: reply
                                        │ not known yet:
                                        ▼
                                     Directory.Wait
                                        │ loader fetches peers    loader.go
                                        │ index finds the answer  index.go
                                        ▼
Squid ◀──────────"7 OK"────────────── helper.reply
```

`Lookup` never waits. If it can't answer, for example because the IP is unknown and may be a new peer, the helper calls `Wait`. With `concurrency` it does so in the background, so other requests aren't held up.

## Rules to keep

**When in doubt, deny.** `ERR` tells Squid "not in the group", which skips `deny` rules. It may only be sent if that is certain. Anything else must be `BH`. That is why the zero value of `membership.Answer` is `Unknown`.

**One reply per request.** Squid matches replies to requests by order, or by channel with `concurrency`. A missing reply shifts all later answers to the wrong requests, and a reply without the expected channel makes Squid abort.

**No allocations when answering from memory.** That is why `Query` has byte slices, and why requests are decoded in place. A request that has to wait is copied first, because its memory is reused for the next line. `TestHandleDoesNotAllocate` checks this.

**Never log the token.** Errors end up in Squid's `cache.log`.

**Don't trust the API to report missing permissions.** NetBird answers a token that can't see everything with `200` and a shorter list. `index.go` detects that.

## Tests

| Command | What it does |
|---------|--------------|
| `go test ./...` | Unit tests. Tests that depend on time use `testing/synctest`, so they don't really wait |
| `./test/squid.sh` | Runs the helper under a real Squid, in the image that the [intercept example](squidgate/intercept.md) uses. Needs Docker |
| `./test/coverage.sh` | Checks that coverage is at least 90% |
| `go test -fuzz FuzzUnescape ./cmd/squidgate` | Fuzzes the decoding of group names. `FuzzParseRequest` does the same for whole requests |
