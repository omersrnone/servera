import { describe, expect, it } from 'vitest'
import type { CanvasService, Deployment } from '@/lib/types'
import { cardLine, firstSentence, liveLine, outcomeOf, reasonOf } from './cardLine'

const deployment = (o: Partial<Deployment> = {}) =>
  ({ id: 'old', status: 'active', statusDetail: '', createdAt: '2026-01-01T10:00:00Z', buildStartedAt: null, config: {}, ...o }) as Deployment

const service = (o: Partial<CanvasService> = {}) =>
  ({
    service: { id: 'a', name: 'api', kind: 'app' },
    config: {},
    deployment: deployment(),
    state: { is: 'online' },
    attention: [],
    domains: [],
    volumes: [],
    replicas: [],
    changes: 0,
    variablesChanged: false,
    settingsChanged: false,
    ...o,
  }) as unknown as CanvasService

const domains = [{ id: 'd', hostname: 'acme.dev', dns: { state: 'live' } }] as unknown as CanvasService['domains']
const attention = [{ kind: 'x', title: 'Listens on 127.0.0.1 only' }] as unknown as CanvasService['attention']

describe('the line of a card', () => {
  it('says nothing of a healthy service without an address, and the address of one that has it', () => {
    expect(cardLine(service())).toBeNull()
    expect(cardLine(service({ domains }))).toEqual({ text: 'acme.dev', tone: 'quiet' })
  })

  it('puts work before trouble, trouble before what a person should see to, and that before changes', () => {
    const all = { domains, attention, changes: 2, variablesChanged: true, failed: deployment({ id: 'new', statusDetail: 'Its image was not found.' }) }
    const next = deployment({ id: 'next', buildStartedAt: '2026-01-01T10:00:05Z' })
    expect(cardLine(service({ ...all, next, state: { is: 'online', doing: 'building', lastFailed: true } }))).toEqual({ text: 'Building', tone: 'work', since: '2026-01-01T10:00:05Z' })
    expect(cardLine(service({ ...all, state: { is: 'online', lastFailed: true } }))).toEqual({ text: 'Its image was not found', tone: 'danger' })
    expect(cardLine(service({ ...all, state: { is: 'online' } }))).toEqual({ text: 'Listens on 127.0.0.1 only', tone: 'warning' })
    expect(cardLine(service({ ...all, attention: [], state: { is: 'online' } }))).toEqual({ text: '2 changes', tone: 'change' })
  })

  it('says first what is lost for good, and still says that something is down', () => {
    const gone = [{ kind: 'tables', title: '14 tables disappeared', broken: true }, ...attention!] as unknown as CanvasService['attention']
    const line = { text: '14 tables disappeared', tone: 'danger' }
    for (const state of [{ is: 'online' }, { is: 'online', lastFailed: true }, { is: 'unknown' }]) expect(cardLine(service({ domains, attention: gone, state } as Partial<CanvasService>))).toEqual(line)
    expect(cardLine(service({ attention: gone, state: { is: 'down' }, deployment: deployment({ statusDetail: 'not responding' }) } as Partial<CanvasService>))?.text).toBe('It stopped answering its health check')
  })

  it('says what held a deploy back, in amber: nothing is down', () => {
    const failed = deployment({ id: 'new', status: 'failed', statusDetail: 'Not switched: /checkout answers 500 on the new version, and 2 other pages are broken too. Visitors still have the version before.' })
    expect(cardLine(service({ domains, failed, state: { is: 'online', lastFailed: true, lastHeld: true } }))).toEqual({ text: 'Held back: /checkout answers 500, and 2 other pages are broken too', tone: 'warning' })
  })

  it('leaves out what is only worth doing, and what cannot be known', () => {
    const idea = [{ kind: 'database', title: 'A newer image is available', idea: true }] as unknown as CanvasService['attention']
    expect(cardLine(service({ attention: idea }))).toBeNull()
    expect(cardLine(service({ attention: [...idea!, ...attention!] }))?.text).toBe('Listens on 127.0.0.1 only')
    expect(cardLine(service({ attention, changes: 2, variablesChanged: true, state: { is: 'unknown' } }))).toEqual({ text: 'Cannot reach', tone: 'quiet' })
  })

  it('times what is under way, not what waits', () => {
    const next = deployment({ id: 'next' })
    expect(cardLine(service({ next, state: { is: 'online', doing: 'deploying' } }))?.since).toBe('2026-01-01T10:00:00Z')
    expect(cardLine(service({ next, state: { is: 'online', doing: 'queued' } }))).toEqual({ text: 'Queued', tone: 'work', since: undefined })
    const held = { ...next, statusDetail: 'Waiting for Postgres' }
    expect(cardLine(service({ next: held, state: { is: 'online', doing: 'queued' } }))).toEqual({ text: 'Waiting for Postgres', tone: 'work' })
    expect(cardLine(service({ next, state: { is: 'online', doing: 'waiting' } }))).toEqual({ text: 'Waiting for Checks', tone: 'work', since: undefined })
  })

  it('says why a service is down, and that it is when nobody knows why', () => {
    expect(cardLine(service({ state: { is: 'down' }, deployment: deployment({ status: 'crashed', statusDetail: 'port 3000 is not accepting connections. See its logs.' }) }))?.text).toBe('Nothing answers on port 3000')
    expect(cardLine(service({ state: { is: 'down' }, replicas: [{ oomKilled: true }] as unknown as CanvasService['replicas'] }))?.text).toBe('It ran out of memory')
    expect(cardLine(service({ state: { is: 'down' } }))?.text).toBe('Down')
  })

  it('names the state of one that does not serve or rests', () => {
    expect(cardLine(service({ domains, state: { is: 'stopped' } }))).toEqual({ text: 'Stopped', tone: 'quiet' })
    expect(cardLine(service({ domains, state: { is: 'asleep' } }))).toEqual({ text: 'Asleep', tone: 'quiet' })
    expect(cardLine(service({ state: { is: 'unknown' } }))).toEqual({ text: 'Cannot reach', tone: 'quiet' })
  })
})

describe('a reason', () => {
  it('ends at its first full stop, as on the server', () => {
    expect(firstSentence('')).toBe('')
    expect(firstSentence('The build failed. See its logs.')).toBe('The build failed')
    expect(firstSentence('exit code 1\nnpm ERR! missing script')).toBe('exit code 1')
    expect(firstSentence('node 22.4 is not available')).toBe('node 22.4 is not available')
    expect(firstSentence('  It did not listen on port 3000.  \n')).toBe('It did not listen on port 3000')
  })

  it.each([
    ['deployment failed: container was killed: out of memory', 'It ran out of memory'],
    ['out of memory', 'It ran out of memory'],
    ['build failed: process "npm run build" did not complete', 'The build failed'],
    ['railpack could not determine how to build this app; add a Dockerfile or set build/start commands', 'Servera cannot tell how to build this app'],
    ['pull image: failed to write JSON message: write tcp 172.21.0.5:8080: write: broken pipe', 'The image cannot be pulled'],
    ['server offline: no server that takes new services is online to run this deployment', 'No server could take it'],
    ['deployment failed: container exited with code 1', 'It stopped while starting'],
    ['deployment failed: the container could not start: unable to find user app', 'The container could not start'],
    ['deployment failed: the container crashed 3 times while starting; check the deploy logs', 'It keeps stopping while it starts'],
    ['deployment failed: not healthy before timeout: port 3000 is not accepting connections', 'Nothing answers on port 3000'],
    ['deployment failed: not healthy before timeout: health check /health returned 503', 'It never passed its health check'],
    ['deployment did not become healthy in time', 'It was not ready in time'],
    ['exited with code 137', 'It stopped by itself'],
    ['not responding: port 3000 is not accepting connections', 'It stopped answering its health check'],
    ['the function has no files yet: write them in its Code tab, or push them with servera functions push', 'The function has no code yet'],
    ['there is no build server: turn off Build on a build server, or make a server one in Servers', 'There is no build server'],
    ['no build server is online: deploy again when one is back', 'No build server is online'],
    ['no build server has the processor of hel1 (amd64): turn off Build on a build server, or add one that has it', 'No build server fits hel1'],
    ['the build servers at Hetzner are arm64 and hel1 is amd64: choose another type in Settings → Sources', 'The build servers at Hetzner do not fit hel1'],
    ['Servera ordered as many build servers within the hour as it may (2): deploy again later, or raise that in Settings → Sources', 'No more build servers this hour'],
    ['the build server at Hetzner did not connect within 15 minutes: it has to reach https://servera.example.com', 'The build server did not connect'],
    ['Hetzner: server limit reached', 'Hetzner gave no build server'],
    ['fsn1 needs an update before it can build for other servers: update Servera on it, then deploy again', 'The build server needs an update first'],
    ['fsn1 does not reach hel1: the firewall of hel1 has to let in UDP 51820', 'fsn1 does not reach hel1'],
    ['copy the image from fsn1: the server it runs on is offline', 'The image could not be copied from fsn1'],
    ['fsn1: the server is offline', 'fsn1 does not answer'],
    ['the disk of fsn1 is full. Make room on it, then deploy again', 'The disk of fsn1 is full'],
    ['railpack: exit status 1', 'The build could not be planned'],
    ['root directory "apps/web" does not exist in the repository', 'There is no folder apps/web in the repository'],
    ['the directory to serve, "dist", does not exist in the source', 'There is no folder dist to serve'],
    ['cannot access https://github.com/acme/api: the repository is private or does not exist. Give Servera read access', 'The repository cannot be read'],
    ['branch, tag or commit "release" not found in https://github.com/acme/api', 'There is no branch, tag or commit release'],
    ['main is now at 1a2b3c4, not the commit 9f8e7d6 this deployment builds; deploy again from the dashboard', 'main has moved on'],
    ['pull image: the registry refused the saved credentials for ghcr.io/acme/api:3, or they cannot read it: check them', 'ghcr.io refused the saved password'],
    ['pull image: the registry refused the saved credentials for acme/api:3.1, or they cannot read it: check them', 'The registry refused the saved password'],
    ['deployment failed: not healthy before timeout: port 9999 is not accepting connections; it last printed: Listening on :80', 'Nothing answers on port 9999'],
    ["pull image: acme/api:1 has no build for this server's processor (arm64): run it on another", "The image does not run on this server's processor"],
    ['deployment failed: not healthy before timeout: health check /: Get "http://srv-web-01a2-0:3000/": dial tcp 10.129.21.9:3000: connect: connection refused', 'Nothing answers on port 3000'],
    ['pull image: there is no image nginx:nope-1 (Error response from daemon: failed to resolve reference "docker.io/library/nginx:nope-1": docker.io/library/nginx:nope-1: not found)', 'There is no nginx:nope-1'],
    ['deployment failed: not healthy before timeout: health check /health: connection refused', 'Nothing answered at /health'],
    ['deployment failed: container exited with code 0', 'It finished at once'],
    ['deployment failed: container exited with code 127; it last printed: [FATAL tini (7)] exec /bin/sh failed: No such file or directory', 'This image has no shell, so it cannot run a start command'],
    ['the disk is full. Free some of it', 'The disk is full'],
  ])('says %j as a person would', (statusDetail, says) => {
    expect(reasonOf({ statusDetail })).toBe(says)
  })

  it('is what the app said last, where it said something', () => {
    expect(reasonOf({ statusDetail: 'deployment failed: container exited with code 1; it last printed: Error: DATABASE_URL is not set' })).toBe('Error: DATABASE_URL is not set')
    const silent = 'deployment failed: not healthy before timeout: health check /: Get "http://srv-web-0:3000/": dial tcp 10.0.0.9:3000: connect: connection refused; it last printed: '
    expect(reasonOf({ statusDetail: silent + '[notice] 7#7: start worker process 54' })).toBe('Nothing answers on port 3000')
    expect(reasonOf(undefined)).toBe('')
  })
})

describe('what a deploy came to', () => {
  it('is live, failed, or neither', () => {
    expect(outcomeOf(service({ deployment: deployment({ id: 'new' }) }), 'new')).toBe('live')
    expect(outcomeOf(service({ deployment: deployment({ id: 'new', status: 'crashed' }) }), 'new')).toBe('failed')
    expect(outcomeOf(service({ failed: deployment({ id: 'new', status: 'failed' }) }), 'new')).toBe('failed')
    expect(outcomeOf(service({ failed: deployment({ id: 'new', status: 'failed', statusDetail: 'Not switched: / answers 500 on the new version. Visitors still have the version before.' }) }), 'new')).toBe('held')
    expect(outcomeOf(service(), 'new')).toBeNull()
    expect(outcomeOf(service({ deployment: deployment({ id: 'new', status: 'removed' }) }), 'new')).toBeNull()
  })

  it('says how long it took, from where the clock began', () => {
    expect(liveLine(deployment({ buildStartedAt: '2026-01-01T10:00:03Z', liveAt: '2026-01-01T10:01:15Z' })).text).toBe('Live · 1 min 12 s')
    expect(liveLine(deployment()).text).toBe('Live')
  })
})
