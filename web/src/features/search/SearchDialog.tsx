import * as RD from '@radix-ui/react-dialog'
import { useQuery } from '@tanstack/react-query'
import { useRouter, useRouterState } from '@tanstack/react-router'
import { Check, Search } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState, type MouseEvent, type RefObject } from 'react'
import { useChoices } from '@/app/useChoices'
import { overlayClass, sheetClass } from '@/components/ui/Dialog'
import { DialogOverlay } from '@/components/ui/DialogOverlay'
import { mapOnScreen } from '@/features/project/mapOnScreen'
import type { ServiceAction } from '@/features/service/serviceActions'
import { api } from '@/lib/api'
import { cn } from '@/lib/cn'
import { focused, giveFocusBack } from '@/lib/focus'
import { serviceTab } from '@/lib/places'
import { keys, meQuery, openingEnvironment, projectQuery, useCanvas, useProjects } from '@/lib/queries'
import { useTheme } from '@/lib/theme'
import { usePasskeys } from '@/features/settings/you/usePasskeys'
import { useWorkspace } from '@/lib/workspace'
import { beginning, find } from './find'
import { LineIcon } from './LineIcon'
import type { Line, World } from './lines'
import { ServiceDoings } from './ServiceDoings'
import { useDeeds } from './useDeeds'
import { readVisits } from './visits'

/**
 * As many rows as the list shows; of the next one half, which says that there are more. It is as high
 * whatever is typed, so nothing moves under the eyes.
 */
const ROWS = 9

/**
 * Search (experience.md): every project, service, volume, server, page and setting, and what can be done
 * to them. One field and one list, the first row ready.
 */
export function SearchDialog({ open, onOpenChange, projectId, environmentId }: { open: boolean; onOpenChange: (o: boolean) => void; projectId?: string; environmentId?: string }) {
  const router = useRouter()
  const { act, dialogs } = useDeeds(projectId, environmentId)
  const field = useRef<HTMLInputElement>(null)
  /** What had the focus when Search was called. */
  const before = useRef<Element | null>(null)
  const giveBack = () => before.current instanceof HTMLElement && giveFocusBack(before.current)
  const choose = ({ does, href, out }: Line, newTab: boolean) => {
    // On its way out it still lies under the pointer: a double click is one press.
    if (!open) return
    // Trying again is answered here, and more may follow what is opened in a tab of its own.
    if (does?.do === 'again') return act(does)
    if (href && (newTab || out)) window.open(href, '_blank', 'noopener')
    if (href && newTab) return
    onOpenChange(false)
    if (href && !out) {
      // On another page the focus is that page's.
      before.current = null
      void router.navigate({ href })
    }
    // The focus is back before the deed: a question it opens returns it there, and a field it leads to keeps it.
    if (does) {
      setTimeout(() => {
        giveBack()
        act(does)
      })
    }
  }
  return (
    <>
      <RD.Root open={open} onOpenChange={onOpenChange}>
        <RD.Portal>
          <DialogOverlay className={overlayClass} />
          <RD.Content
            aria-describedby={undefined}
            onOpenAutoFocus={(e) => {
              e.preventDefault()
              before.current = focused()
              field.current?.focus()
            }}
            onCloseAutoFocus={(e) => {
              e.preventDefault()
              if (document.activeElement === document.body) giveBack()
            }}
            className={cn('fixed top-3 left-1/2 z-50 w-[calc(100vw-1.5rem)] max-w-[640px] -translate-x-1/2 sm:top-[14vh] sm:w-[calc(100vw-2rem)]', sheetClass)}
          >
            <RD.Title className="sr-only">Search</RD.Title>
            <Panel field={field} projectId={projectId} environmentId={environmentId} choose={choose} />
          </RD.Content>
        </RD.Portal>
      </RD.Root>
      {dialogs}
    </>
  )
}

function Panel({ field, projectId, environmentId, choose }: { field: RefObject<HTMLInputElement | null>; projectId?: string; environmentId?: string; choose: (line: Line, newTab: boolean) => void }) {
  const router = useRouter()
  const [query, setQuery] = useState('')
  const [doings, setDoings] = useState<World['doings']>({})
  const tell = useCallback((id: string, actions: ServiceAction[]) => setDoings((d) => ({ ...d, [id]: actions })), [])
  const { world, loading, failed } = useWorld(projectId, environmentId, doings)

  const { lines, ready, ask, gap } = useMemo(() => {
    const again: Line[] = failed ? [{ id: 'again', name: 'Projects could not be loaded', where: 'Try Again', icon: { glyph: 'again' }, does: { do: 'again' } }] : []
    if (query.trim()) {
      const found = find(query, world)
      return { ...found, lines: [...found.lines, ...again], gap: undefined }
    }
    // Without the projects it would be a list that moves once they are there.
    if (loading) return { lines: [], ready: true, ask: [], gap: undefined }
    const { recent, here, ask } = beginning(world, ROWS - again.length)
    // Nothing was typed and nothing opened before: then nothing is done either.
    return { lines: [...again, ...recent, ...here], ready: again.length + recent.length > 0 || !here[0]?.does, ask, gap: recent.length > 0 ? here[0]?.id : undefined }
  }, [query, world, loading, failed])

  const { chosen, list, onKeyDown, point, reset } = useChoices(
    lines.map((l) => l.id),
    (id, newTab) => choose(lines.find((l) => l.id === id)!, newTab),
    { ready },
  )
  const waiting = loading || ask.some((a) => !(a.serviceId in doings))
  // What is chosen is read ahead, like a link under the pointer, so that it is there on Enter.
  const next = lines.find((l) => l.id === chosen)
  const ahead = next?.out ? undefined : next?.href
  useEffect(() => {
    if (!ahead) return
    const timer = setTimeout(() => {
      const { pathname, searchParams } = new URL(ahead, window.location.origin)
      void router.preloadRoute({ to: pathname, search: Object.fromEntries(searchParams) } as never)
    }, 100)
    return () => clearTimeout(timer)
  }, [ahead, router])
  const [scrolled, setScrolled] = useState(false)

  return (
    <>
      <label className="flex h-16 items-center gap-3.5 px-5">
        <Search className="size-5 shrink-0 text-fg-subtle" />
        <input
          ref={field}
          role="combobox"
          aria-label="Search"
          aria-expanded
          aria-controls="search-results"
          aria-autocomplete="list"
          aria-activedescendant={chosen && `search-${chosen}`}
          autoComplete="off"
          autoCorrect="off"
          spellCheck={false}
          enterKeyHint="go"
          placeholder="Search"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value)
            reset()
          }}
          onKeyDown={onKeyDown}
          className="h-full min-w-0 flex-1 bg-transparent text-title outline-none placeholder:text-fg-subtle"
        />
      </label>
      <div
        ref={list}
        id="search-results"
        role="listbox"
        aria-label="Results"
        onScroll={(e) => setScrolled(e.currentTarget.scrollTop > 0)}
        className={cn(
          'h-[294px] scroll-pb-2 overflow-y-auto overscroll-contain border-t px-2 pb-2 transition-colors sm:h-[422px] sm:max-h-[calc(82vh-4rem)]',
          // A line only when something lies under the field.
          scrolled ? 'border-border' : 'border-transparent',
        )}
      >
        {lines.map((l) => (
          <Row key={l.id} line={l} gap={l.id === gap} chosen={l.id === chosen} onPointerMove={point(l.id)} onChoose={(newTab) => choose(l, newTab)} />
        ))}
        {lines.length === 0 && !waiting && (
          <p role="status" className="flex h-full items-center justify-center text-body text-fg-muted">
            Nothing found
          </p>
        )}
      </div>
      {ask.map((at) => (
        <ServiceDoings key={at.serviceId} at={at} tell={tell} />
      ))}
    </>
  )
}

function Row({ line, gap, chosen, onPointerMove, onChoose }: { line: Line; gap: boolean; chosen: boolean; onPointerMove: (e: React.PointerEvent) => void; onChoose: (newTab: boolean) => void }) {
  const Tag = line.href ? 'a' : 'div'
  return (
    <>
      {gap && <div aria-hidden className="mx-2.5 my-1 h-px bg-border sm:my-2" />}
      <Tag
        id={`search-${line.id}`}
        role="option"
        aria-selected={chosen}
        data-chosen={chosen || undefined}
        href={line.href}
        tabIndex={-1}
        onPointerMove={onPointerMove}
        // The focus stays in the field.
        onMouseDown={(e: MouseEvent) => e.preventDefault()}
        onClick={(e: MouseEvent) => {
          e.preventDefault()
          onChoose(e.metaKey || e.ctrlKey)
        }}
        className={cn('flex h-11 cursor-default items-center gap-3 rounded-menu px-2.5 text-lead select-none', chosen && 'bg-surface-2')}
      >
        <LineIcon icon={line.icon} danger={line.danger} />
        <span className={cn('truncate', line.danger && 'text-danger')}>{line.name}</span>
        {line.where && <span className="min-w-0 shrink-[3] truncate text-body text-fg-subtle">{line.where}</span>}
        {line.on && <Check aria-label="Current" className="ml-auto size-4 shrink-0 text-fg-muted" />}
      </Tag>
    </>
  )
}

/** Everything Search can look through, from what the pages have loaded already and what they have not. */
function useWorld(projectId: string | undefined, environmentId: string | undefined, doings: World['doings']): { world: World; loading: boolean; failed: boolean } {
  const { pathname, search } = useRouterState({ select: (s) => s.location })
  const { service, volume, tab } = search as { service?: string; volume?: string; tab?: unknown }
  const { current, workspaces } = useWorkspace()
  const { preference } = useTheme()
  const me = useQuery(meQuery)
  const passkeys = usePasskeys().shown
  const admin = me.data?.user.admin ?? false
  const projects = useProjects()
  const servers = useQuery({ queryKey: keys.nodes, queryFn: api.nodes })
  const project = useQuery({ ...projectQuery(projectId ?? ''), enabled: !!projectId })
  const environments = project.data?.environments
  const opening = openingEnvironment(environments ?? [])?.id
  const canvas = useCanvas(projectId ?? '', environmentId ?? opening)
  const [visits] = useState(readVisits)
  const [map] = useState(() => !!mapOnScreen())

  const world = useMemo<World>(
    () => ({
      admin,
      role: current?.role,
      twoStep: me.data?.user.twoStep,
      passkeys,
      projects: projects.data ?? [],
      servers: (admin && servers.data) || [],
      buildServer: me.data?.temporaryBuildServers || servers.data?.some((n) => n.buildServer),
      workspaces,
      workspaceId: current?.id,
      theme: preference,
      visits,
      path: pathname,
      projectId,
      env: environmentId === opening ? undefined : environmentId,
      serviceId: service,
      volumeId: volume,
      tab: serviceTab(tab),
      map,
      environments: environments ?? [],
      services: canvas.data?.services ?? [],
      doings,
    }),
    [admin, current, projects.data, servers.data, workspaces, preference, visits, pathname, projectId, environmentId, opening, service, volume, tab, map, environments, canvas.data, doings, me.data, passkeys],
  )
  const failed = !projects.data && projects.failureCount > 0
  return { world, loading: !projects.data && !failed, failed }
}
