import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Package } from 'lucide-react'
import { DisconnectIcon, LeaveIcon } from '@/components/ui/acts'
import { useId, useState } from 'react'
import { GitProviderMark, GitReposMark } from '@/components/GitProviderMark'
import { Group, Row } from '@/components/Pane'
import { BranchPicker, RepoPicker } from '@/components/RepoPicker'
import { DockerMark } from '@/components/SourceMarks'
import { FieldButton } from '@/components/ui/FieldButton'
import { MenuItem, MenuSeparator } from '@/components/ui/Menu'
import { errorMessage } from '@/lib/api'
import { GIT_PROVIDER_NAMES, repoLabel, repoName, repoProvider } from '@/lib/github'
import { meQuery, useNodes } from '@/lib/queries'
import type { Builder, ServiceConfig } from '@/lib/types'
import { githubReposQuery, useWorkspace } from '@/lib/workspace'
import { checkInside, checkStaticDir } from './checks'
import { isOn, isSet, withValue, type Edit, type SettingPath } from './config'
import { SourceDialogs, type Asked } from './ConnectSource'
import { Advanced, Anchor, ChoiceRow, Column, FieldMenu, SettingRow, SwitchRow, TextRow, type Option } from './fields'
import { FunctionSource } from './FunctionSource'
import { ImageSource } from './ImageSource'
import { cleanRoot, folderSuggestions } from './pathSuggestions'
import { RequestSource } from './RequestSource'
import { useRepoTree } from './useRepoTree'
import { useSave, useSettings, useWaiting } from './useSettings'
import { WatchPathsRow } from './WatchPaths'

/** Where the code or the image comes from, and how it becomes a deployment. */
export function Source() {
  const { config } = useSettings()
  const [asked, ask] = useState<Asked | null>(null)
  const { type } = config.source
  if (type === 'code') return <FunctionSource />
  if (type === 'http') return <RequestSource />
  return (
    <>
      {type === 'repo' ? <RepoSource ask={ask} /> : type === 'image' ? <ImageSource ask={ask} /> : <NoSource ask={ask} />}
      <SourceDialogs asked={asked} onClose={() => ask(null)} />
    </>
  )
}

type Ask = (asked: Asked) => void

/** Nothing is connected: what can be. Files deployed from someone's computer need nothing more. */
function NoSource({ ask }: { ask: Ask }) {
  const { ctx, config, canEdit } = useSettings()
  const uploaded = !!(ctx.node.next ?? ctx.node.deployment)?.source.upload
  return (
    <Group>
      {uploaded ? <SettingRow id="source" title="Deployed from a computer" /> : !canEdit && <SettingRow id="source" title="Source" value="None" />}
      {canEdit && (
        <Anchor id={uploaded ? 'connect' : 'source'}>
          <div className="divide-y divide-border">
            <Row lead={<GitReposMark className="size-5!" />} title="Use a Repository…" onPress={() => ask({ kind: 'repo' })} />
            <Row lead={<DockerMark className="size-5!" />} title="Use an Image…" onPress={() => ask({ kind: 'image' })} />
          </div>
        </Anchor>
      )}
      {uploaded && <Advanced rows={[rootDirectory(config), build(config)]} />}
    </Group>
  )
}

function RepoSource({ ask }: { ask: Ask }) {
  const { config } = useSettings()
  return (
    <Group>
      <RepositoryRow ask={ask} />
      <BranchRow />
      <SwitchRow path="source.autoDeploy" />
      {config.source.autoDeploy && <SwitchRow path="source.waitForCI" hint="A push whose checks fail is not deployed." />}
      <Advanced rows={[rootDirectory(config), build(config), { id: 'source.watchPaths', set: isSet(config, 'source.watchPaths'), row: <WatchPathsRow /> }]} />
    </Group>
  )
}

const rootDirectory = (config: ServiceConfig) => ({ id: 'source.rootDir', set: isSet(config, 'source.rootDir'), row: <RootDirectoryRow /> })
const BUILD: SettingPath[] = ['build.buildCommand', 'build.dockerfilePath', 'build.staticDir', 'build.spaFallback', 'build.buildServer']
const build = (config: ServiceConfig) => ({ id: 'build.builder', brings: BUILD, set: ['build.builder' as const, ...BUILD].some((p) => isSet(config, p)), row: <BuildRows /> })

/** A repository's own page: GitHub's, or that of the server it is on. */
const pageOf = (repo: string) => (repoProvider(repo) === 'github' ? `https://github.com/${repo}` : repo.replace(/\.git$/, ''))

function RepositoryRow({ ask }: { ask: Ask }) {
  const { config, canEdit } = useSettings()
  const qc = useQueryClient()
  const save = useSave()
  const { current: workspace } = useWorkspace()
  const field = useId()
  const waiting = useWaiting(['source.repo'])
  const repo = repoName(config.source.repo)
  const provider = repoProvider(repo)
  const mark = <GitProviderMark provider={provider} className="size-4" />
  if (!canEdit) {
    return <SettingRow id="source.repo" title="Repository" waiting={waiting} value={<span className="flex items-center gap-2">{mark}<span className="truncate">{repoLabel(repo)}</span></span>} />
  }
  return (
    <SettingRow id="source.repo" title="Repository" waiting={waiting} htmlFor={field} problem={save.error ? errorMessage(save.error) : undefined} wide>
      <Column>
        <RepoPicker
          value={repo}
          // A new repository builds its own default branch until another is picked.
          onChange={(r, branch) => save.mutate((c) => ({ ...c, source: { ...c.source, repo: r, branch: branch ?? '' } }))}
          trigger={
            <FieldButton
              id={field}
              aria-label={`Repository: ${repoLabel(repo)}`}
              icon={mark}
              noChevron
              className="pr-11!"
              // Listing every repository takes GitHub a few seconds: it starts before the list is opened.
              onPointerEnter={() => void qc.prefetchQuery(githubReposQuery(workspace?.id))}
            >
              {repoLabel(repo)}
            </FieldButton>
          }
        />
        <FieldMenu label="More about the repository">
          <MenuItem icon={<LeaveIcon />} onSelect={() => window.open(pageOf(repo), '_blank', 'noopener,noreferrer')}>
            {provider === 'git' ? 'Open Repository' : `Open on ${GIT_PROVIDER_NAMES[provider]}`}
          </MenuItem>
          <MenuItem icon={<Package />} onSelect={() => ask({ kind: 'image' })}>
            Use an Image Instead…
          </MenuItem>
          <MenuSeparator />
          <MenuItem icon={<DisconnectIcon />} danger onSelect={() => ask({ kind: 'disconnect', name: repoLabel(repo) })}>
            Disconnect…
          </MenuItem>
        </FieldMenu>
      </Column>
    </SettingRow>
  )
}

function BranchRow() {
  const { config, canEdit } = useSettings()
  const save = useSave()
  const field = useId()
  const waiting = useWaiting(['source.branch'])
  const branch = config.source.branch ?? ''
  if (!canEdit) return <SettingRow id="source.branch" title="Branch" waiting={waiting} value={branch || 'Default branch'} />
  return (
    <SettingRow id="source.branch" title="Branch" waiting={waiting} htmlFor={field} problem={save.error ? errorMessage(save.error) : undefined} wide>
      <Column>
        <BranchPicker id={field} repo={repoName(config.source.repo)} value={branch} onChange={(b) => save.mutate((c) => withValue(c, 'source.branch', b))} />
      </Column>
    </SettingRow>
  )
}

function RootDirectoryRow() {
  const { config } = useSettings()
  const tree = useRepoTree()
  const { rootDir } = config.source
  // The one it has is no choice.
  const folders = folderSuggestions(tree.folders, rootDir).filter((f) => cleanRoot(f) !== cleanRoot(rootDir))
  return (
    <TextRow
      path="source.rootDir"
      hint="The folder it is built from, for a repository with several apps."
      placeholder="/"
      check={checkInside}
      mono
      suggest={{ items: folders, label: 'Folders of the repository', mono: true, narrows: true, footer: tree.note, onFocus: tree.read }}
    />
  )
}

const BUILDERS: Array<Option<Builder | 'automatic'>> = [
  { value: 'automatic', label: 'Automatic', hint: 'The Dockerfile if there is one, otherwise Railpack.' },
  { value: 'railpack', label: 'Railpack', hint: 'Finds out the language and builds without a Dockerfile.' },
  { value: 'dockerfile', label: 'Dockerfile', hint: 'Builds the Dockerfile with BuildKit.' },
  { value: 'static', label: 'Static files', hint: 'Serves a folder of HTML, CSS and JavaScript as it is.' },
]

/** How it is built, and the one or two things that way of building can be told. */
function BuildRows() {
  const { config } = useSettings()
  const nodes = useNodes(30_000)
  const me = useQuery(meQuery)
  const save = useSave()
  const builder = config.build.builder || 'automatic'
  return (
    <>
      <ChoiceRow
        id="build.builder"
        title="Builder"
        waiting={useWaiting(['build.builder'])}
        problem={save.error ? errorMessage(save.error) : undefined}
        value={builder}
        options={BUILDERS}
        onPick={(v) => save.mutate(((c) => withValue(c, 'build.builder', v === 'automatic' ? '' : v)) satisfies Edit)}
      />
      {builder === 'static' && (
        <>
          <TextRow path="build.staticDir" hint="From the root directory. Left empty, it is public if there is one, else the root directory itself." placeholder="Automatic" check={checkStaticDir} mono />
          <SwitchRow path="build.spaFallback" hint="A path without a file is answered with index.html, so an app that has its own routes loads on any of them." />
        </>
      )}
      {builder === 'dockerfile' && <TextRow path="build.dockerfilePath" hint="From the root directory." placeholder="Dockerfile" check={checkInside} mono />}
      {(builder === 'automatic' || builder === 'railpack') && <TextRow path="build.buildCommand" hint="Used in place of the command Railpack finds." placeholder="Automatic" mono long />}
      {(isOn(config, 'build.buildServer') || me.data?.temporaryBuildServers || nodes.data?.some((n) => n.buildServer)) && <SwitchRow path="build.buildServer" hint="Its image is then copied to the server it runs on." />}
    </>
  )
}
