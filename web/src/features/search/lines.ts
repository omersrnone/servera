// A line of Search: a thing, a place, a setting or something to do, all of one kind so that one list
// holds them; and what it needs to know to make them.
import type { ReactNode } from 'react'
import type { ServiceTab } from '@/lib/places'
import type { ThemePreference } from '@/lib/theme'
import type { CanvasService, Environment, ProjectListItem, Service, SourceConfig, Workspace } from '@/lib/types'
import type { ServiceAction } from '../service/serviceActions'
import type { Named } from './rank'
import type { Rights } from './settings'
import type { Visit } from './visits'

export interface ServiceAt {
  projectId: string
  serviceId: string
  /** As an address has it: nothing for the environment the project opens on. */
  env?: string
}

/** What a line does, when it does not lead somewhere. */
export type Deed =
  | { do: 'service'; at: ServiceAt; action: ServiceAction['id'] }
  | { do: 'deploy'; services: Array<{ id: string; name: string }> }
  | { do: 'theme'; theme: ThemePreference }
  | { do: 'workspace'; id: string }
  | { do: 'review' | 'add' | 'arrange' | 'fit' | 'new-environment' | 'sync' | 'new-workspace' | 'shortcuts' | 'deleted' | 'sign-out' | 'again' }

export type Glyph =
  | Exclude<Deed['do'], 'service' | 'theme'>
  | ServiceTab
  | ThemePreference
  | 'project'
  | 'environment'
  | 'preview'
  | 'volume'
  | 'server'
  | 'map'
  | 'health'
  | 'web'
  | 'guides'

export type Icon =
  | { glyph: Glyph }
  | { logo: string }
  | { service: Pick<Service, 'template' | 'icon' | 'kind'>; source: SourceConfig }
  | { drawn: ReactNode }

export interface Line extends Named {
  id: string
  icon: Icon
  /** Where it leads; a modifier opens it in a new tab. */
  href?: string
  /** It leads out of the dashboard, so it opens beside it. */
  out?: boolean
  does?: Deed
  danger?: boolean
  /** It is what is chosen now. */
  on?: boolean
}

export interface World extends Rights {
  projects: ProjectListItem[]
  servers: Array<{ id: string; name: string }>
  /** One of the servers builds for the others, or one is ordered to. */
  buildServer?: boolean
  workspaces: Workspace[]
  workspaceId?: string
  theme: ThemePreference
  visits: Visit[]
  /** The address that is open. */
  path: string
  projectId?: string
  env?: string
  serviceId?: string
  volumeId?: string
  tab?: ServiceTab
  /** The map is in view, with its cards to arrange. */
  map: boolean
  /** The open project, as its map has it. */
  environments: Environment[]
  services: CanvasService[]
  /** What can be done now to the services that were asked about, as their own pages say it. */
  doings: Record<string, ServiceAction[]>
}

export const address = (path: string, search: Record<string, string | undefined> = {}) => {
  const q = new URLSearchParams(Object.entries(search).flatMap(([k, v]) => (v ? [[k, v]] : []))).toString()
  return q ? `${path}?${q}` : path
}

export const projectAddress = (id: string, search?: Record<string, string | undefined>) => address(`/projects/${id}`, search)
