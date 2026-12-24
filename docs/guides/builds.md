# Builds

Servera builds every Git or uploaded (`servera up`) source on the server that runs it, or on a
[build server](#on-a-build-server) when the service asks for one, with BuildKit
([ADR 0006](../adr/0006-builds.md)):

- **Railpack** (zero-config) when there is no Dockerfile: it detects Node, Python, Go, PHP, Ruby,
  Java, Rust, Elixir, Deno, .NET, static sites and more, like Railway.
- **Dockerfile** when the source has one at the configured path (default `Dockerfile`), or when the
  builder is set to `dockerfile`.
- **Static** only when the builder is set to `static`: a folder of files served as it is, with no
  build step ([below](#static-sites)).

Build settings come from the service (set in the dashboard, or with `servera.ts` and
`servera config apply`), and `railway.json` / `railway.toml` in the source override them
([config as code](config-as-code.md)). All variables are available to the build:
as BuildKit secrets with Railpack, as build arguments with a Dockerfile.

Per-language notes (versions, start commands, frameworks) are in the [languages guide](languages.md).

## Static sites

Pick **Static files** (Settings → Source → Advanced → **Builder**, or `builder: "static"` in
`servera.ts`) for a site that is already HTML, CSS and JS in the repository: a hand-written site,
documentation generated and committed, a landing page in a repository that also holds other code.
Railpack serves such a site on its own only when it finds `index.html` at the root, a `public/`
folder or a `Staticfile`, and not when the repository also has a `package.json` or another
language's files; **Static files** always serves the folder you choose
([ADR 0048](../adr/0048-static-builder.md)).

- **Directory to serve** (`staticDir`): relative to the root directory, for example `public` or
  `docs/site`. Left empty, it is `public` when the source has that folder, and otherwise the root
  directory itself; `.` serves the root directory even when there is a `public` folder. Everything
  in the served folder can be downloaded, so with the root directory that includes files such as
  `package.json`; prefer a folder that holds only the site. It must exist in the source, and may
  contain only letters, digits and `. _ - @ + ~ /`.
- **Single-page app** (`spaFallback`, off by default): paths with no file are answered with
  `index.html`, so a client-side route such as `/settings/profile` loads on refresh. Off, a missing
  page is a 404 (or your `404.html`). With it on, `/health` also answers with `index.html` (still
  `200`), as with Railpack's own fallback.

The site is served by Caddy on `$PORT` with compression, common security headers and a `/health`
path, the same image Railpack builds for a static site it detects. `.git` and `.env` files are
never served. The build log says `Building as a static site from <dir>`, with the folder it chose. There is no build step,
so the build command is not used: a site that needs one (Vite, Astro, Hugo...) stays on Railpack,
which builds it and serves its output. Railpack's `RAILPACK_CONFIG_FILE`, `RAILPACK_INSTALL_CMD`,
`RAILPACK_BUILD_CMD` and `RAILPACK_START_CMD` variables are not passed to a static build, since
they would switch it back to another provider or replace Caddy. A `Caddyfile` at the root directory
replaces the generated one, and then the single-page app setting is yours to add to it.

## Dockerfile notes

- **Cache mounts are per service.** `RUN --mount=type=cache,target=/root/.npm` works as usual, and
  the cache is kept between builds of the same service. Servera prefixes the cache id with the
  service, so two services never share or overwrite each other's caches; you do not need to set
  `id=` yourself (an `id=` you set is kept, under the same prefix). Variables work anywhere in the
  mount. A variable named `BUILDKIT_CACHE_MOUNT_NS` has no effect: Servera sets it.
- **Layers of `RUN` steps are per service too.** A step that did not change is not run again when the
  same service builds again. Another service with the same Dockerfile runs it once for itself; base
  images are shared.
- **`# syntax=` lines are ignored.** Builds use the Dockerfile frontend bundled with BuildKit, which
  supports current Dockerfile syntax (heredocs, `RUN --mount`, `COPY --link`, and so on). Experimental
  `1-labs` features are not available.
- **Build steps reach the internet, not Servera.** `RUN` steps can download packages but cannot reach
  your databases or other services by their internal names: build-time migrations belong in a
  pre-deploy command, which runs inside the environment.

## Build cache

BuildKit keeps what earlier builds made: base images, installed dependencies, layers, cache mounts.
A build whose dependencies did not change skips installing them again. Each server keeps its own
cache, within limits:

| Limit | Default | Means |
|---|---|---|
| Maximum | 20 GB | the cache is cleaned down to this |
| Free | 10 GB | when the disk has less free space than this, the cache is cleaned further |
| Reserved | 2 GB | the cache is never cleaned below this |

BuildKit cleans up a few seconds after a build, and when it starts, the least recently used entries
first. Services that build often stay fast; one that has not been built for a while installs its
dependencies and pulls its base images again, so its next build takes longer. Cache mounts and
sources that no build used for two days are kept to 512 MB in all.

To change the limits, set `SERVERA_BUILD_CACHE_LIMITS` to `reserved,free,maximum` in megabytes
(BuildKit's `--oci-worker-gc-keepstorage`) in `/opt/servera/.env` on the server, and restart the
builder. A build that is running at that moment fails:

```bash
SERVERA_BUILD_CACHE_LIMITS=2000,10000,10000
```

```bash
cd /opt/servera && docker compose up -d servera-buildkit
```

`docker exec servera-buildkit buildctl du` shows what the cache holds, and
`docker exec servera-buildkit buildctl prune` empties it; the next build of every service is then a
full one. That is the quickest way to make room when a deployment ends with "The server's disk is full".

## On a build server

A build can need far more processor and memory than the app it makes. A build server takes that off the
servers your apps run on: the service is built there, the finished image is copied to its own server, and
starts there ([ADR 0120](../adr/0120-build-servers.md)).

1. [Add a server](servers.md#adding-a-server), at any provider or at home, with the processor your other
   servers have (`amd64` or `arm64`).
2. In **Servers**, choose **Use as Build Server** in its menu. It takes no new services then; what runs on
   it already stays until you move it. The server Servera itself runs on cannot be one. **Stop Using as
   Build Server** makes it an ordinary server again.
3. In a service's **Settings → Source → Advanced**, turn on **Build on a build server**, which is there once
   you have one or Hetzner is connected. In `servera.ts` it is `build: { buildServer: true }`.

Good to know:

- **It gets the source and the variables of what it builds:** use a server you trust as much as the ones
  your apps run on. Lose one, and you replace those variables and any lasting Git token it could have used.
- **It builds two at once.** More say **Waiting for a build server**, and the oldest is next. The server's
  page shows what it is building.
- **Nothing is built elsewhere instead.** While no build server is online a deployment waits up to five
  minutes, then fails and says so; what runs keeps running. Deploy again when one is back, or turn the
  setting off. When there is none at all, **Build on Its Own Server** on the failed deployment does that and
  deploys.

A service that is not built, from an image or a function, runs the same with the setting on.

### Temporary servers at Hetzner

Without a build server of your own, or when all its places are taken, Servera can order one at Hetzner
Cloud and delete it again ([ADR 0122](../adr/0122-temporary-build-servers.md)).

1. In [Hetzner Console](https://console.hetzner.com/projects), make a project for this and in it, under
   **Security → API tokens**, a token with **Read & Write**.
2. An administrator pastes it in **Settings → Sources → Hetzner build servers**. Servera chooses the
   cheapest server with 4 processors and 8 GB; choose another there. Its processor must be of the kind
   your servers have.
3. Say how much it may take: **Builds at once on a server** (2 at first; they share its processor and
   memory) and **Most servers an hour** (2 at first).

Good to know:

- **It costs money at Hetzner.** Hetzner charges every started hour in full, so a build costs at least one
  hour of the server you chose, also one that fails after a minute. Builds in the same hour use the same
  server and cost nothing more. A few minutes before each hour ends, a server that is not building is
  deleted; one that is in use stays for another hour.
- **The limit is on what you pay for.** A server counts from its order until the hour it costs is over,
  also when it is deleted sooner. Builds beyond the limit wait for a place, the oldest deployment first;
  with no build server to wait for, the deployment fails and says so. Restarting Servera starts the count
  again.
- **More builds than fit take another server**, up to the limit. It is deleted as soon as it has nothing to
  build and no build waits for it: only one stays for more.
- **Your own build servers come first.** One is ordered when they have no place, and also while they are
  off.
- **The first build takes longer to begin.** The server has to start and install Servera's agent, and its
  [build cache](#build-cache) is empty. The next ones in that hour start at once and find the cache.
- **A cancelled deployment does not cancel the server.** It starts for the next build, which is usually the
  newer push that cancelled the first.
- **Your servers must be reachable**, as for [any server that joins](servers.md#adding-a-server): UDP 51820
  between the two, and the dashboard's address. An installation that is private or behind a Cloudflare
  Tunnel cannot order one; a build server of your own works there.
- **Nothing is left behind.** The server is deleted whatever became of its builds, and Servera looks for
  forgotten ones when it starts and every five minutes. While they cannot be deleted, it does not give up
  the token either, unless you choose **Disconnect Anyway**. If Servera itself stays off, look in Hetzner
  Console: they are called `servera-build-…`. Servera deletes only servers it ordered itself.

## Symlinks

Symlinks in the source that point outside it (for example to `/etc/...` on the server that builds) are
removed before the build, and each one is named in the build log. Symlinks inside the source, and
absolute links to paths that exist only in the image (such as `/app/node_modules/.bin/...`), are
kept.

## Root directory

For monorepos, set the service's root directory: the build context is that directory. It must be
inside the repository; a root directory that is a symlink out of the repository fails the build.

Since a build reads nothing outside it, a push deploys the service only when it changes a file under
the root directory, unless you set watch paths ([GitHub](github.md), [ADR 0078](../adr/0078-root-directory-watch-scope.md)).
Watch paths replace that scope and can reach elsewhere in the repository; `/**` deploys on every
push.
