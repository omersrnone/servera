import { expect, it } from 'vitest'
import type { ClusterNode, NodeContents, NodeService, NodeVolume } from '@/lib/types'
import { buildsLost, lostWith, takers } from './contents'

const MB = 2 ** 20
const node = { name: 'a', online: true, capacity: { diskBytes: 1000 * MB, diskFree: 400 * MB } } as ClusterNode
const service = (name: string, memory: number, cpuPercent: number, over: Partial<NodeService> = {}) =>
  ({ serviceId: name, serviceName: name, projectId: 'p', projectName: 'shop', environmentId: 'e', environmentName: 'production', state: 'healthy', containers: 1, healthy: 1, restarts: 0, memoryBytes: memory * MB, cpuPercent, ...over }) as NodeService
const volume = (id: string, serviceName: string, used: number, over: Partial<NodeVolume> = {}) =>
  ({ id, name: id, mountPath: `/${id}`, usedBytes: used * MB, serviceId: serviceName || null, serviceName, projectId: 'p', projectName: 'shop', environmentId: 'e', environmentName: 'production', ...over }) as NodeVolume
const contents: NodeContents = {
  services: [service('small', 10, 80), service('large', 300, 1, { environmentName: 'staging' })],
  others: [{ name: 'build', state: 'running', cpuPercent: 50, memoryBytes: 100 * MB }],
  building: [],
  buildsFor: [],
  volumes: [volume('one', 'large', 20), volume('two', 'large', 100), volume('left', '', 5)],
  deleted: [],
  onlyBackups: 0,
  reported: true,
}

it('puts what takes the most of the measure first', () => {
  expect(takers(node, contents, 'memory').map((t) => [t.name, t.figure])).toEqual([
    ['large', '300 MB'],
    ['Builds and jobs', '100 MB'],
    ['small', '10 MB'],
  ])
  expect(takers(node, contents, 'cpu').map((t) => [t.name, t.figure])).toEqual([
    ['small', '0.8 vCPU'],
    ['Builds and jobs', '0.5 vCPU'],
    ['large', '0.01 vCPU'],
  ])
})

it('names an environment only where it is not production', () => {
  expect(takers(node, contents, 'memory').map((t) => t.of)).toEqual(['shop · staging', undefined, 'shop'])
})

it('shows what takes the disk, and at the end what has no name', () => {
  const list = takers(node, contents, 'disk')
  expect(list.map((t) => [t.name, t.of, t.figure])).toEqual([
    ['large', 'shop · /two', '100 MB'],
    ['large', 'shop · /one', '20 MB'],
    ['left', 'shop', '5 MB'],
    ['Everything else', undefined, '475 MB'],
  ])
  expect(list.map((t) => !!t.to)).toEqual([true, true, false, false])
  expect(list.map((t) => t.trouble?.text)).toEqual([undefined, undefined, 'No service uses it', undefined])
})

it('knows whose a volume is while its service does not run there', () => {
  const [db] = takers(node, { ...contents, services: [], volumes: [volume('data', 'db', 5, { serviceTemplate: 'postgres' })] }, 'disk')
  expect(db.service?.serviceTemplate).toBe('postgres')
})

it('says how a service is only when it is not simply online', () => {
  const said = (over: Partial<NodeService>) => takers(node, { ...contents, others: [], services: [service('a', 1, 1, over)] }, 'memory')[0].trouble?.text
  expect(said({})).toBeUndefined()
  expect(said({ state: 'failed', restarts: 3 })).toBe('Down, restarted 3 times')
  expect(said({ containers: 3, healthy: 2 })).toBe('2 of 3 online')
  expect(said({ state: 'starting', healthy: 0, restarts: 1 })).toBe('Starting, restarted once')
})

it('gives no figures of now for a server that does not answer', () => {
  const away = takers({ ...node, online: false }, { ...contents, services: [service('a', 9, 1, { state: 'failed' })] }, 'memory')
  expect(away).toHaveLength(1)
  expect(away[0]).toMatchObject({ figure: '', trouble: undefined })
})

it('names what is lost with a server that is removed', () => {
  expect(lostWith({ deleted: [], onlyBackups: 0 })).toBe('')
  expect(lostWith({ deleted: [], onlyBackups: 1 })).toBe('1 backup without a copy elsewhere goes with it.')
  expect(lostWith({ deleted: ['orders-db', 'photos'], onlyBackups: 0 })).toBe('orders-db and photos can no longer be put back.')
  expect(lostWith({ deleted: ['a', 'b', 'c', 'd'], onlyBackups: 12 })).toBe('12 backups without a copy elsewhere go with it, and 4 deleted things can no longer be put back.')
})

it('says what cannot be deployed without the last build server, and nothing while there is another', () => {
  const one = { id: 'a', buildServer: true } as ClusterNode
  const other = { id: 'b', buildServer: false } as ClusterNode
  const lost = (buildsFor: string[], servers = [one, other]) => buildsLost(one, servers, { buildsFor })
  expect(lost(['api'])).toBe('api is built on it. It cannot be deployed until there is another build server.')
  expect(lost(['api', 'web', 'worker', 'site', 'docs'])).toBe('api, web, worker and 2 others are built on it. They cannot be deployed until there is another build server.')
  expect([lost([]), lost(['api'], [one, { ...other, buildServer: true }]), buildsLost(other, [one, other], { buildsFor: ['api'] })]).toEqual(['', '', ''])
  expect(buildsLost(one, [one], { buildsFor: ['api'] }, true)).toBe('') // one is ordered instead
  expect(buildsLost(one, [one], undefined)).toBe('What is built on it cannot be deployed until there is another build server.')
})
