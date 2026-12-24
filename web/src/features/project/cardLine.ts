import { openHost, primaryDomain } from '@/lib/domainState'
import { duration, pluralize } from '@/lib/format'
import { pendingChanges } from '@/lib/pending'
import { heldFor, serves, serviceWord } from '@/lib/status'
import type { CanvasService, Deployment } from '@/lib/types'

/** What a card says under its name: one thing, the most important to know about the service now. */
export interface CardLine {
  text: string
  tone: 'work' | 'done' | 'danger' | 'warning' | 'change' | 'quiet'
  /** The time runs beside it, from this moment on. */
  since?: string
}

/** A reason up to its first full stop, as the server cuts it (firstSentence in internal/server/state.go). */
export function firstSentence(reason: string | null | undefined): string {
  const line = (reason ?? '').trim().split('\n')[0]
  const stop = line.indexOf('. ')
  return (stop < 0 ? line : line.slice(0, stop)).trim().replace(/\.$/, '')
}

/** What a failed deployment ends with (internal/server/deployer.go, internal/agent), in the words of its page. */
const meanings: Array<[RegExp, string]> = [
  [/^.*\bout of memory$/, 'It ran out of memory'],
  [/^there is no build server:.*/, 'There is no build server'],
  [/^no build server is online:.*/, 'No build server is online'],
  [/^no build server has the processor of (\S+).*/, 'No build server fits $1'],
  [/^the build servers at Hetzner are \w+ and (\S+) is .*/, 'The build servers at Hetzner do not fit $1'],
  [/^Servera ordered as many build servers within the hour.*/, 'No more build servers this hour'],
  [/^the build server at Hetzner has no disk space left.*/, "The build server's disk is full"],
  [/^the build server at Hetzner did not connect.*/, 'The build server did not connect'],
  [/^Servera has no public address here.*/, 'No build server can be ordered here'],
  [/^Hetzner: .*/, 'Hetzner gave no build server'],
  [/^\S+ needs an update before it can build.*/, 'The build server needs an update first'],
  [/^(\S+ does not reach \S+): .*/, '$1'],
  [/^copy the image from (\S+): .*/, 'The image could not be copied from $1'],
  [/^(\S+): (?:the server is offline|the agent restarted|agent disconnected)$/, '$1 does not answer'],
  [/^build failed\b.*/, 'The build failed'],
  [/^railpack could not determine .*/, 'Servera cannot tell how to build this app'],
  [/^railpack\b.*/, 'The build could not be planned'],
  [/^root directory "(.+)" does not exist.*/, 'There is no folder $1 in the repository'],
  [/^the directory to serve, "(.+)", does not exist.*/, 'There is no folder $1 to serve'],
  [/^dockerfile "(.+)" not found.*/, 'There is no $1 in the repository'],
  [/^cannot access .*/, 'The repository cannot be read'],
  [/^cannot build .*/, 'The repository cannot be built'],
  [/^branch, tag or commit "(.+)" not found.*/, 'There is no branch, tag or commit $1'],
  [/^(.+) is now at \S+, not the commit .*/, '$1 has moved on'],
  [/^pull image: the registry refused the saved credentials for ([^\s/,:]+\.[^\s/,]+)[/,].*/, '$1 refused the saved password'],
  [/^pull image: the registry refused the saved credentials\b.*/, 'The registry refused the saved password'],
  [/^pull image: \S+ has no build for .*/, "The image does not run on this server's processor"],
  [/^pull image: there is no image (?:\S*\/)?([^\s/]+?):?(?:\s.*)?$/, 'There is no $1'],
  [/^pull image: (.+?) limits how often .*/, '$1 lets no more be pulled for now'],
  [/^pull image: .*/, 'The image cannot be pulled'],
  [/^pre-deploy command .*/, 'The pre-deploy command failed'],
  [/^resolve variables: .*/, 'A variable cannot be resolved'],
  [/^the service has no source\b.*/, 'There is nothing to deploy yet'],
  [/^the function has no files yet\b.*/, 'The function has no code yet'],
  [/^preparing the function failed\b.*/, 'The function could not be prepared'],
  [/^this server's agent is older than .*/, 'Its server needs an update first'],
  [/^the previous deployment did not stop\b.*/, 'The previous deployment did not stop'],
  [/^server offline: the (?:server|node) holding this service's volume .*/, 'The server its volume is on does not answer'],
  [/^server offline: .*/, 'No server could take it'],
  [/^container exited with code 0$/, 'It finished at once'],
  [/^container exited .*/, 'It stopped while starting'],
  [/^the container could not start\b.*/, 'The container could not start'],
  [/^the container crashed .*/, 'It keeps stopping while it starts'],
  [/^(?:not healthy before timeout: )?port (\d+) .*/, 'Nothing answers on port $1'],
  [/^not healthy before timeout: health check .*:(\d+): connect: connection refused.*/, 'Nothing answers on port $1'],
  [/^not healthy before timeout: health check (\S+): .*/, 'Nothing answered at $1'],
  [/^not healthy before timeout: health .*/, 'It never passed its health check'],
  [/^(not healthy before timeout|deployment did not become healthy)\b.*/, 'It was not ready in time'],
  [/^exited with code .*/, 'It stopped by itself'],
  [/^not responding\b.*/, 'It stopped answering its health check'],
]

/** Every command is given to a shell, and an image may have none. */
const noShell = /exec:? "?(?:\/bin\/)?sh"?(?: failed)?: .*(?:no such file|not found)/i

/** Why a deployment failed, short enough for a card: the app's own last words, else what happened, or '' when nobody said. */
export function reasonOf(d: Partial<Pick<Deployment, 'statusDetail'>> | null | undefined): string {
  const held = heldFor(d?.statusDetail)
  if (held) return `Held back: ${held.replace(' on the new version', '')}`
  const [what, printed] = (d?.statusDetail ?? '').replace(/^deployment failed: /, '').split('; it last printed: ')
  // One that kept running and was never ready did not say why: its last line may be "Listening on :80".
  if (printed && noShell.test(printed)) return `This image has no shell, so it cannot run a ${what.startsWith('pre-deploy') ? 'pre-deploy' : 'start'} command`
  if (printed && !what.startsWith('not healthy') && !what.endsWith(' code 0')) return firstSentence(printed)
  if (noShell.test(what)) return 'This image has no shell, so it cannot run a start command'
  const said = firstSentence(what)
  const meaning = meanings.find(([words]) => words.test(said))
  return meaning ? said.replace(...meaning) : said.charAt(0).toUpperCase() + said.slice(1)
}

/** When the work on a deployment began: with its build, or, where nothing is built, when it was asked for. */
const began = (d: Deployment) => d.buildStartedAt ?? d.createdAt

/**
 * What the service is doing, what is wrong with it, what a person should see to, what waits for a
 * deploy, how it is reached: the first of these there is. A healthy one without an address says nothing.
 */
export function cardLine(item: CanvasService): CardLine | null {
  const { state } = item
  const word = serviceWord(state)
  if (word.busy) {
    const d = item.next ?? item.deployment
    // A deploy that waits for its turn or for the checks has nothing to time yet.
    const runs = state.doing === 'building' || state.doing === 'deploying' || state.doing === 'moving'
    // "Waiting for Postgres": what holds it up says more than that something does.
    const holds = state.doing !== 'waiting' && d?.statusDetail.startsWith('Waiting for ')
    if (holds) return { text: d!.statusDetail, tone: 'work' }
    return { text: word.label, tone: 'work', since: runs && d ? began(d) : undefined }
  }
  if (state?.is === 'down') {
    const oom = item.replicas?.some((r) => r.oomKilled)
    return { text: (oom ? 'It ran out of memory' : reasonOf(item.deployment)) || word.label, tone: 'danger' }
  }
  // The tables are gone whatever became of the last deployment, and whether the server answers or not.
  const lost = item.attention?.find((a) => a.broken)
  if (lost) return { text: lost.title, tone: 'danger' }
  if (state?.lastFailed) return { text: reasonOf(item.failed) || 'Last deployment failed', tone: state.lastHeld ? 'warning' : 'danger' }
  // Nobody can say whether the rest is still so.
  if (state?.is === 'unknown') return { text: word.label, tone: 'quiet' }
  // What is only worth doing is in the one list, not on the map.
  const need = item.attention?.find((a) => !a.idea)
  if (need) return { text: need.title, tone: 'warning' }
  const pending = pendingChanges(item)
  if (pending.any) return { text: pluralize(pending.count, 'change'), tone: 'change' }
  // One that rests answers, but says why it takes a moment.
  if (!serves(state) || state.is === 'asleep' || state.is === 'idle') return { text: word.label, tone: 'quiet' }
  const domain = primaryDomain(item.domains) ?? item.domains[0]
  return domain ? { text: openHost(domain), tone: 'quiet' } : null
}

/** What a deploy a card was showing at work came to; null when it was cancelled, or another took its place. */
export function outcomeOf(item: CanvasService, deploymentId: string): 'live' | 'held' | 'failed' | null {
  if (item.failed?.id === deploymentId) return heldFor(item.failed.statusDetail) ? 'held' : 'failed'
  if (item.deployment?.id !== deploymentId) return null
  const { status } = item.deployment
  return status === 'active' ? 'live' : status === 'failed' || status === 'crashed' ? 'failed' : null
}

/** "Live · 1 min 12 s": said for a moment after a deploy went well. */
export function liveLine(d: Deployment | null): CardLine {
  const took = d?.liveAt ? Date.parse(d.liveAt) - Date.parse(began(d)) : NaN
  return { text: took > 0 ? `Live · ${duration(took)}` : 'Live', tone: 'done' }
}
