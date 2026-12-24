# 0122. Temporary build servers at Hetzner

- **Status:** Proposed
- **Date:** 2026-12-24
- **Refines:** [0006 Builds](0006-builds.md), [0011 Multi-node](0011-multi-node.md),
  [0120 Build servers](0120-build-servers.md)

## Context

A build server of one's own (ADR 0120) is paid for all month, for the few minutes a day something is
built. Hetzner Cloud sells servers by the hour through an API, and a server that joins, builds and gives
its image back is here already.

## Decision

1. **No setting of its own for a service.** `build.buildServer` asks for a build server; one of the
   installation's own comes first. When none has a place, or none is online, and Hetzner is connected, a
   temporary one is used. Everything else about building there is ADR 0120's: the wait, the names of
   images, the token that only reads code, and what a failure says.
2. **It is a node in the private network only** (`nodes.temporary`). It joins with the ordinary join
   command, given to it as cloud-init user data. It is in no list of servers, gets no routes, certificates
   or services, counts in no vote and raises no alert. `ListNodes` and `OnlineNodes` leave it out, so
   code that asks for the servers need not know about it. Its copy of the image goes with it and is not
   counted.
3. **One Hetzner project for the installation**, connected by an administrator in Settings → Sources: a
   token (sealed, as Cloudflare's is), a server type and a location. The type suggested first is the
   cheapest with 4 processors and 8 GB of the first server's architecture.
4. **A server takes as many builds at once as the administrator says** (2 at first, at most 20), of any
   service with the setting. Builds wait in the one line there is for all build servers, the oldest first,
   and another server is ordered for a build only when every free place, those of servers that are still
   starting among them, is for an older one. The fullest temporary server gets the next build, so that the
   others run out of work.
5. **An administrator limits what can be spent**: how many servers are paid for in an hour, 2 at first, at
   most 20. A server counts from its order until the hour it costs is over, even when it is deleted sooner,
   so ordering and deleting many short-lived ones does not get around it. Only an order Hetzner refused
   does not count. At the limit, as when Hetzner itself gives the project no more, builds wait for a place.
6. **One stays until its hour is over, the others go when they have nothing to build.** Hetzner charges
   every started hour in full, so the last server waits for the next build. Three minutes before each hour
   since it was ordered ends, it is deleted unless it is building. An idle hour counted from the last build
   would nearly always start, and pay for, a second one. None goes while a build waits for a place on it,
   nor before the image it built is copied.
7. **The order belongs to the installation, not to the deployment** that needed it first. A newer push
   cancels that deployment, and others may be waiting for the same server: it starts all the same, and
   goes by rule 6. When an order fails, the builds that waited then do not order again: they wait for a
   place on another build server if there is one, and end with Hetzner's reason if there is none.
8. **It is always deleted**, whatever becomes of its builds. Its server at Hetzner carries this
   installation's id and its node's id as labels, and is found by them, so one whose order was never
   answered is found too. Which servers there are is kept in memory: a sweep at the start and every five
   minutes deletes the ones this control plane does not know, so a restart costs a warm server and never
   leaves one behind. Only servers with both labels, and this installation's id, are ever deleted.
9. **The token stays while servers may be left**, since nothing but it can delete them. Disconnecting or
   replacing it deletes them first, and is refused when that fails. A person can disconnect anyway, and is
   told what to look for at Hetzner; a token Hetzner no longer accepts can be replaced.
10. **Refused before a server is ordered:** an installation without a public address (private, or behind a
    tunnel), where a server's address has to be known before it can join (ADR 0115) and a new server has
    none yet; a service's server that is offline or cannot take an image; a type whose processor is not
    that of the service's server; and one more server while the last that joined does not reach the
    service's server over the private network.
11. **Nobody signs in to it.** It is made with an SSH key whose private half is thrown away, since Hetzner
    gives a server without a key a root password. The metadata address, which gives the user data and the
    node token in it to anything that asks, is made unreachable before the agent is installed: a build
    runs other people's code.

## Alternatives considered

- **A server for each build, deleted after it:** simpler, and three builds in an hour cost three hours and
  each start without a cache. Services sharing a server is nothing new: every server builds for all of them,
  apart from each other (ADR 0016).
- **A snapshot with the agent installed:** starts sooner, and has to be made, paid for and renewed with
  every release.
- **SSH from the control plane, without an agent:** a second way to build and to move images.
- **A limit in money a month:** Hetzner's prices change and its invoice is the only true sum. Servers an
  hour is what Servera can keep, and the dialog says what that costs.
- **Several providers behind an interface:** one is asked for. Another can come when it is.

## Consequences

- The first build waits for a server to start and install the agent, and starts with an empty build cache.
- It costs at least one hour of the server at Hetzner; other builds in that hour cost nothing more while
  they find a place on it. Every further server costs an hour of its own, however short its build.
- The orders that count for the limit are kept in memory: a restart starts the count again, and deletes the
  servers there were.
- The build server gets what any server gets for a build: the source or the token to read it, and the
  service's variables. It has a node token for as long as it exists, which ends with it.
- The service's server and the build server have to reach each other over UDP 51820, and the build server
  has to reach the dashboard's address.
- A build server takes one of the 126 places in the private network while it exists.
