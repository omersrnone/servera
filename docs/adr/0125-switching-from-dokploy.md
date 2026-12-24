# 0125. Switching from Dokploy: the cutover there is, with one command

- **Status:** Proposed
- **Date:** 2026-12-24

## Context

A move from Railway ends with a switch: pause the apps there, copy the data once more, point the domains
here, and Move Back ([ADR 0025](0025-moving-from-railway.md)). A project from Dokploy comes over
([ADR 0121](0121-moving-from-dokploy.md)) and so does its data ([ADR 0123](0123-copying-data-from-dokploy.md)),
but its domains are pointed here by hand, and what its apps write meanwhile is lost unless somebody
remembers to stop them first. Servera cannot read Dokploy's databases by itself: a person runs a command
there. Its key is not kept.

## Decision

1. **The same cutover, with the same steps.** DNS, certificates, Cloudflare's proxy, Move Back and "all or
   nothing" are the code that Railway's switch runs. Only pausing, copying and starting again differ.
2. **One command does it all.** The switch copies the data itself, so copying before it is a choice, for
   whoever wants to try the project with its data first. Where all of it was copied already, the last copy can
   be turned off, and there is no command at all; the dialog says what that leaves behind.
3. **Nothing stops before the command runs.** The switch waits for it, up to an hour. Once
   its script runs as root, it says so; Servera stops the apps and only then lets it read. A command that
   nobody runs, or that `sudo` refuses, costs no downtime.
4. **Applications are stopped through Dokploy's API** (`application.stop`), so that Dokploy shows them as
   stopped. The script sees to it that they did, and gives up after two minutes.
5. **The apps of a Compose stack are stopped by the script**, one by one. Dokploy stops only a whole stack,
   with the database that is still to be read. Without a copy the whole stack is stopped. Dokploy's
   `compose.start` brings back both.
6. **The key is typed again for the switch, and for Move Back.** It stays in memory while they run. It is tried
   with a read before anything starts. It needs the right to deploy.
7. **Whatever ends the switch early starts the apps again:** a copy that fails, a certificate that does not
   come, Cancel, and the end of the script, which says so to Servera also after Ctrl-C.
8. **A command from before the switch stops working when the switch starts**, and none is made after it: it
   would write over what was written here since.

## Alternatives considered

- **Always a copy before and one with the switch**, as for Railway: there it costs a click, here a second
  command on another server.
- **A command that stays there and waits for the switch:** one command as well, but a root process on a
  production server for days.
- **Stopping and starting by command alone, without the key:** Move Back, and starting again after a lost
  connection, would need a person on that server while the site is down.
- **Keeping the key until the move is finished:** one question less, for a key that opens all of Dokploy.

## Consequences

- The site is down from the moment the command runs until the domains point here: as long as the copy takes, and
  about a minute more.
- Move Back does not bring back what was written here.
- After a restart of Servera a switch is over. Its apps stay stopped on Dokploy until Move Back, with the key.
- Dokploy starts an application with one replica, whatever it had; the next deploy there sets its number again.
- A push to a repository that Dokploy deploys by itself starts an app there again.
- The command stops and copies only what the server it runs on can reach. An app of a Compose stack on another
  server of Dokploy goes on running.
- `internal/server/moveswitch_docker_test.go` runs the command against a Swarm with an application, a Compose
  stack and a Swarm stack where `SERVERA_TEST_SWITCH_DOCKER` is set.
