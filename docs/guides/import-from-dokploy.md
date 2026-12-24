# Move from Dokploy

Servera can recreate a [Dokploy](https://dokploy.com) project from Dokploy's API: its environments,
applications, databases, Compose files, variables and domains. It **only reads** from Dokploy: your apps
keep running there, and nothing on it changes. Dokploy's API gives out every secret of the project, so
only an administrator of the Servera installation can start the move.

**The data does not come over yet.** Databases and volumes start empty here, and you point the domains
at Servera yourself ([what is left to do by hand](#after-the-import)).

## What you need

- **The address you open Dokploy at**, over HTTPS. Plain `http://` works only for an address on a private
  network, as the answers carry the project's secrets. If you open Dokploy at `http://<ip>:3000`,
  [give it a domain first](#give-dokploy-a-domain-with-https).
- **An API key**, from your profile in Dokploy. Make one for the move, and delete it there
  after the import: Servera does not keep it ([ADR 0121](../adr/0121-moving-from-dokploy.md)).
- If your repositories are private: the [GitHub App](github.md) installed on their owner, or your
  [Git server](git-servers.md) connected.

### Give Dokploy a domain with HTTPS

1. At your DNS provider, add an A record for a name such as `dokploy.example.com` that points to the IP address of
   Dokploy's server. Ports 80 and 443 have to be open there.
2. In Dokploy, open **Settings → Web Server**.
3. Under **Server Domain**, enter the name and your email, turn **HTTPS** on, choose **Let's Encrypt** as the
   certificate provider, and save.
4. Once Dokploy opens at `https://dokploy.example.com`, enter that in Servera.

## Steps

**+ → Move from Dokploy** (the page `/import/dokploy`) asks one thing at a time:

1. **The address and the key.**
2. **The projects.** Tick one, several or all; each becomes a project of its own here. A key that sees only one
   goes straight on.
3. **What Comes Over**: the environments, services, databases and domains of each project, all of them ticked.
   Untick what should stay behind. A project of which nothing is ticked is not made. A line in amber is something to see to yourself, and **To Look At** names what
   has no service here at all.

**Import** makes the projects, one after the other, and deploys them. If one fails, those before it stay, and
pressing Import again goes on with the rest. **Import Without Deploying**, under **⋯**, only makes them,
which is the better choice when an app must not start on an empty database.

### After the import

**Moving from Dokploy**, at the top left of the project's map, shows the import, the check of the
services and **Finish the move**. It does not follow the data or the domains, so go through these
yourself:

1. **Copy the data**: load a dump into each database, and copy the files of the volumes by hand.
2. **Check** each service on its generated address.
3. **Point the domains here** at your DNS provider ([domains](domains.md)).
4. **Finish…**, in the panel, once everything works. It takes the steps off the map. Dokploy keeps the
   project until you delete it there.

## How things are mapped

| Dokploy | Servera |
|---|---|
| Environment | An environment of the same name |
| Application from GitHub, GitLab, Gitea or a Git URL over HTTPS | The repository, with its branch, directory and watch paths |
| Application from an image | The image. For a private one, sign in to its registry first |
| Nixpacks, Railpack | [Railpack](builds.md) |
| Dockerfile, static | The same |
| PostgreSQL, MySQL, MariaDB, MongoDB, Redis | A [managed database](databases.md) with the same user, password and database name, empty |
| Compose file, written in Dokploy or kept in a repository | Its services, as with a [Compose file](compose.md) |
| Domain | A custom domain, or a generated one for `*.sslip.io` |
| No domain | None: the service stays inside the project |
| Published port, external port of a database | A [TCP proxy](tcp-proxy.md) with a new address: update what connects from outside |
| Port that a Compose file binds to `127.0.0.1` or a private address | None: it stays private |
| Volume, bind mount | A [volume](volumes.md) at the same path, empty, backed up daily |
| Replicas, CPU and memory limits, command | The same |

- **A service exists only in its own environment**, as on Dokploy. When two environments have a service
  of the same name, the second gets its environment's name: `web-staging`. A long name is cut to make room for it.
- **Private names keep working.** Dokploy's apps reach each other by names such as `shop-postgres-a1b2c3`.
  The services here answer to them too, so a `DATABASE_URL` stays as it is.
- **`${{project.X}}` and `${{environment.X}}` are filled in** with their values. Changing one later means
  changing it in each service.
- **Build arguments and build secrets become variables**, as a build here gets every variable of its service
  ([builds](builds.md)). The running app gets them too, which what comes over says for each secret. Where the app
  has a variable of the same name with another value, the app's stays.
- **A Compose file in a repository** is read from the copy Dokploy deployed, whichever Git server it is on: one
  that was never deployed there does not come. What it builds is connected to the repository, with its
  folder, Dockerfile and build arguments, and private repositories need their Git server connected first. Each
  service is on its own from then on: a later change of the Compose file in the repository changes nothing here.
- **`env_file: .env`** gives a service the variables of the stack, as on Dokploy. Other files are named in what
  comes over.

## What is not imported

What comes over names each of these on the service it belongs to:

- the data of databases and volumes, and backups
- schedules, by name: make their jobs again, as a service with a cron schedule for example. Those that Dokploy
  runs on a server, not in a service, are not looked at
- applications from Bitbucket, Azure DevOps, SSH addresses or an uploaded folder: connect a repository after
  the import
- build stages, and files written in Dokploy
- libSQL databases
- domains for a path, redirects, and names and passwords in front of an app: **the app is open to anyone with
  its address**, so look at these before you deploy
- published UDP ports and Swarm settings

## Over the API

- `POST /api/v1/import/dokploy/projects {url, key}` lists the projects and their environments.
- `POST /api/v1/import/dokploy/plan {url, key, projectId, environmentIds?}` shows what will be created, with
  variable *names* only, and the warnings.
- `POST /api/v1/import/dokploy {url, key, projectId, environmentIds?, withoutServices?, withoutDomains?, deploy?, workspaceId?}`
  makes the project. `"deploy": false` only creates it.
- `GET /api/v1/projects/{id}/migration` and `POST …/migration/finish` are the same as for a
  [move from Railway](import-from-railway.md). Copying the data and the switch answer 409.
