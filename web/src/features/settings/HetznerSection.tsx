import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { Row } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { ErrorState } from '@/components/ui/EmptyState'
import { Form } from '@/components/ui/Form'
import { Field, Input, Select } from '@/components/ui/Input'
import { Ext } from '@/components/ui/Steps'
import { api, errorMessage } from '@/lib/api'
import { hetznerQuery, keys } from '@/lib/queries'
import type { HetznerStatus } from '@/lib/types'
import { NameLine } from './NameLine'

/**
 * Hetzner as one line of Settings → Sources (ADR 0122): with an API token, services that ask for it
 * are built on a server ordered there when they need one. The dialog connects it, or says which server.
 */
export function HetznerRow() {
  const status = useQuery(hetznerQuery)
  const [dialog, setDialog] = useState({ open: false, n: 0 })
  const st = status.data
  const value = !st ? undefined : st.connected ? `${st.serverType} in ${st.location}` : 'Not connected'
  const error = status.error ? errorMessage(status.error) : st?.error
  return (
    <>
      <Row
        title={<NameLine name="Hetzner build servers" value={value && !error && <span className="animate-fade-in">{value}</span>} />}
        note={error}
        tone="danger"
        onPress={() => (st ? setDialog((x) => ({ open: true, n: x.n + 1 })) : void status.refetch())}
      />
      {st && <HetznerDialog key={dialog.n} st={st} open={dialog.open} onOpenChange={(open) => setDialog((x) => ({ ...x, open }))} />}
    </>
  )
}

function HetznerDialog({ st, open, onOpenChange }: { st: HetznerStatus; open: boolean; onOpenChange: (open: boolean) => void }) {
  const qc = useQueryClient()
  const [asking, setAsking] = useState(false)
  const [token, setToken] = useState('')
  const [kind, setKind] = useState(`${st.serverType} ${st.location}`)
  const [builds, setBuilds] = useState(st.buildsPerServer)
  const [servers, setServers] = useState(st.maxServers)
  const save = useMutation({
    mutationFn: () => {
      const [serverType, location] = kind.trim().split(' ')
      return api.saveHetzner({ token: token.trim() || undefined, serverType, location, buildsPerServer: builds || undefined, maxServers: servers || undefined })
    },
    meta: { silent: true }, // shown in the form
    onSuccess: (next) => {
      qc.setQueryData(keys.hetzner, next)
      void qc.invalidateQueries({ queryKey: keys.me }) // where the setting is shown hangs on it
      setToken('')
      setKind(`${next.serverType} ${next.location}`)
      setBuilds(next.buildsPerServer)
      setServers(next.maxServers)
      if (st.connected) onOpenChange(false) // else it shows the server that was chosen, to change it
    },
  })
  const disconnect = useMutation({
    mutationFn: api.disconnectHetzner,
    meta: { silent: true }, // shown in the dialog
    onSuccess: () => {
      setAsking(false)
      onOpenChange(false)
      void qc.invalidateQueries({ queryKey: keys.hetzner })
      void qc.invalidateQueries({ queryKey: keys.me })
    },
  })
  const choices = st.serverTypes.flatMap((t) =>
    t.locations.map((l) => ({
      value: `${t.name} ${l.name}`,
      price: Number(l.priceHourly),
      label: `${t.name} in ${l.name}: ${t.cores} vCPU${t.arch === 'arm64' ? ' (ARM)' : ''}, ${t.memoryGB} GB, ${Number(l.priceHourly)} an hour`,
    })),
  )
  const price = choices.find((c) => c.value === kind)?.price
  // Disconnecting was refused because servers may be left: the next press goes ahead all the same.
  const refused = disconnect.error ? errorMessage(disconnect.error) : undefined
  return (
    <>
      <DialogRoot open={open && !asking} onOpenChange={onOpenChange}>
        <DialogContent
          title={st.connected ? 'Hetzner Build Servers' : 'Connect Hetzner'}
          description={st.connected ? st.error : 'Services set to build on a build server are then built on one ordered there, when none of your own has a place. One stays for other builds until the hour you pay Hetzner for is over.'}
        >
          <Form className="flex flex-col gap-5" onSend={() => save.mutate()}>
            {st.connected && choices.length > 0 && (
              <Field label="Server" htmlFor="hetzner-type" hint="Its processor has to be of the kind your servers have. Prices are Hetzner’s, without VAT.">
                <Select id="hetzner-type" value={kind} onChange={(e) => setKind(e.target.value)}>
                  {!choices.some((c) => c.value === kind) && <option value={kind}>{`${st.serverType} in ${st.location}: not available`}</option>}
                  {choices.map((c) => (
                    <option key={c.value} value={c.value}>
                      {c.label}
                    </option>
                  ))}
                </Select>
              </Field>
            )}
            {st.connected && (
              <Field label="Builds at once on a server" htmlFor="hetzner-builds" hint="For more, another server is ordered. It is deleted as soon as it has nothing to build.">
                <Select id="hetzner-builds" value={builds} onChange={(e) => setBuilds(Number(e.target.value))}>
                  {Array.from({ length: 20 }, (_, i) => (
                    <option key={i} value={i + 1}>
                      {i + 1}
                    </option>
                  ))}
                </Select>
              </Field>
            )}
            {st.connected && (
              <Field label="Most servers an hour" htmlFor="hetzner-servers" hint={`${price ? `At most ${Math.round(servers * price * 1e4) / 1e4} an hour at Hetzner. ` : ''}Builds beyond it wait for a place.`}>
                <Select id="hetzner-servers" value={servers} onChange={(e) => setServers(Number(e.target.value))}>
                  {Array.from({ length: 20 }, (_, i) => (
                    <option key={i} value={i + 1}>
                      {i + 1}
                    </option>
                  ))}
                </Select>
              </Field>
            )}
            <Field
              label={st.connected ? 'New API token' : 'API token'}
              htmlFor="hetzner-token"
              wants={!st.connected && !token.trim() && 'Paste the token'}
              hint={
                <>
                  {st.connected && 'Left empty, the one you gave stays. '}
                  <Ext href="https://console.hetzner.com/projects">Create one in Hetzner Console</Ext> with Read & Write, under Security, best in a project of its own.
                </>
              }
            >
              <Input id="hetzner-token" type="password" autoComplete="off" spellCheck={false} value={token} aria-invalid={!!save.error} onChange={(e) => setToken(e.target.value)} />
            </Field>
            {save.error && <ErrorState message={errorMessage(save.error)} />}
            <DialogFooter
              aside={
                st.connected && (
                  <Button variant="destructive" onClick={() => setAsking(true)}>
                    Disconnect…
                  </Button>
                )
              }
            >
              <DialogCancel />
              <Button type="submit" variant="primary" loading={save.isPending}>
                {st.connected ? 'Save' : 'Connect'}
              </Button>
            </DialogFooter>
          </Form>
        </DialogContent>
      </DialogRoot>
      <ConfirmDialog
        open={asking}
        onOpenChange={(open) => {
          setAsking(open)
          if (!open) disconnect.reset()
        }}
        title="Disconnect Hetzner?"
        description={refused ? `${refused}. If you disconnect anyway, look in Hetzner Console for servers called servera-build-… and delete them: they cost money until you do.` : 'Servera deletes its build servers and forgets the token. Services set to build on a build server then need one of your own. What runs keeps running.'}
        confirmLabel={refused ? 'Disconnect Anyway' : 'Disconnect'}
        danger
        loading={disconnect.isPending}
        onConfirm={() => disconnect.mutate(!!refused)}
      />
    </>
  )
}
