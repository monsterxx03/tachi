// Terminal panel data sources.
//
// The right-side terminal panel is one component; where its data comes from is this one
// difference. The local backend talks to this window's own AgentService (the PC the panel has
// always talked to); the remote backend talks to another machine's terminal endpoints through
// desktop/remote_client.go. Both render with the same types (TerminalEntryVO /
// TerminalSnapshotVO), so the panel needs no second set of shapes.
//
// One real asymmetry: opening a path token clicked in the screen only makes sense on the machine
// the terminal runs on. The local backend resolves it against this machine's filesystem and
// opens the preview; the remote backend leaves `openPath` unset, so the click does nothing
// (URLs still open in this machine's browser — that is where the reader wants them).

import { Events } from '@wailsio/runtime'
import {
  AgentService,
  type StartShellResultVO,
  type TerminalEntryVO,
  type TerminalSnapshotVO,
} from '../bindings/github.com/monsterxx03/tachi/desktop'
import type { OpenFile } from './useFileTree'

export type TerminalBackend = {
  list(sessionId: string): Promise<TerminalEntryVO[]>
  snapshot(sessionId: string, name: string): Promise<TerminalSnapshotVO | null>
  startShell(sessionId: string): Promise<StartShellResultVO>
  write(sessionId: string, name: string, data: string): Promise<string>
  resize(sessionId: string, name: string, cols: number, rows: number): Promise<string>
  dismiss(sessionId: string, name: string): Promise<string>
  privacy(sessionId: string, name: string, enabled: boolean): Promise<string>
  mouse(
    sessionId: string,
    name: string,
    action: number,
    button: number,
    mods: number,
    col: number,
    row: number,
    cellW: number,
    cellH: number,
  ): Promise<string>
  openURL(url: string): Promise<void>
  /** Absent for a remote terminal: the path lives on the other machine's filesystem. */
  openPath?: (sessionId: string, termDir: string, raw: string, onOpenFile?: (file: OpenFile) => void) => Promise<void>
  /** Terminal updates and "re-read what is on screen" hints for the sessions this backend serves. */
  subscribe(onTerminal: (sessionId: string, name: string) => void, onRefresh: (sessionId: string) => void): () => void
}

export const localTerminalBackend: TerminalBackend = {
  list: (sessionId) => AgentService.ListSessionTerminals(sessionId).then((list) => list || []),
  snapshot: (sessionId, name) => AgentService.GetTerminalSnapshot(sessionId, name).then((snap) => snap ?? null),
  startShell: (sessionId) => AgentService.StartSessionShell(sessionId),
  write: (sessionId, name, data) => AgentService.WriteSessionTerminal(sessionId, name, data),
  resize: (sessionId, name, cols, rows) => AgentService.ResizeSessionTerminal(sessionId, name, cols, rows),
  dismiss: (sessionId, name) => AgentService.DismissSessionTerminal(sessionId, name),
  privacy: (sessionId, name, enabled) => AgentService.SetSessionTerminalPrivacy(sessionId, name, enabled),
  mouse: (sessionId, name, action, button, mods, col, row, cellW, cellH) =>
    AgentService.SendSessionTerminalMouse(sessionId, name, action, button, mods, col, row, cellW, cellH),
  openURL: async (url) => {
    await AgentService.OpenURL(url)
  },
  openPath: async (sessionId, termDir, raw, onOpenFile) => {
    const res = await AgentService.ResolveTerminalPath(sessionId, termDir, raw)
    if (!res?.exists || !res.absPath) return
    if (res.isDir) {
      await AgentService.OpenPath(res.absPath)
      return
    }
    if (onOpenFile) {
      onOpenFile({
        path: res.absPath,
        name: res.name || res.absPath.split('/').pop() || res.absPath,
        root: res.root || '',
        label: res.label || '',
        mode: 'preview',
        line: res.line && res.line > 0 ? res.line : undefined,
      })
    } else {
      await AgentService.OpenPath(res.absPath)
    }
  },
  subscribe: (onTerminal, onRefresh) => {
    const offTerm = Events.On('agent:terminal_updated', (event) => {
      const d = event.data as { sessionId?: string; name?: string } | null
      onTerminal(d?.sessionId || '', d?.name || '')
    })
    const offTasks = Events.On('agent:tasks_changed', (event) => {
      const d = event.data as { sessionId?: string } | null
      onRefresh(d?.sessionId || '')
    })
    return () => {
      offTerm?.()
      offTasks?.()
    }
  },
}

// The protocol's terminal refusals in the words a reader can act on (mobile: terminal_failed,
// no_terminal; the machine being unreachable comes back already worded). Anything unknown is
// passed through: seeing an unfamiliar code beats swallowing why nothing happened.
function remoteTerminalText(code: string): string {
  if (!code || code === 'ok') return 'ok'
  switch (code) {
    case 'terminal_failed':
      return '那台机器上的终端已结束，或操作没成功'
    case 'no_terminal':
      return '这个终端已经关了'
    case 'no_session':
      return '这段对话已经不在了'
    case 'unauthorized':
      return '令牌已失效，在远端机器上重新配对'
  }
  return code
}

export function remoteTerminalBackend(hostId: string): TerminalBackend {
  const wrap = async (p: Promise<string>): Promise<string> => {
    const code = await p.catch((e) => String(e))
    return remoteTerminalText(code)
  }
  return {
    list: async (sessionId) => {
      const [list, why] = await AgentService.RemoteListTerminals(hostId, sessionId).catch(
        () => [null, '连不上这台机器'] as [null, string],
      )
      // Throwing (not []) matters: an empty list makes the panel start a shell by itself on the
      // first load. A failed read must stay a failed read, not a new shell on that machine.
      if (why) throw new Error(remoteTerminalText(why))
      return list || []
    },
    snapshot: async (sessionId, name) => {
      const [snap, why] = await AgentService.RemoteTerminalSnapshot(hostId, sessionId, name).catch(
        () => [null, '连不上这台机器'] as [null, string],
      )
      if (why === 'no_terminal') return null
      if (why) throw new Error(remoteTerminalText(why))
      return snap ?? null
    },
    startShell: async (sessionId) => {
      const [res, why] = await AgentService.RemoteStartShell(hostId, sessionId).catch(
        () => [{ name: '', error: '' }, '连不上这台机器'] as [StartShellResultVO, string],
      )
      if (why) return { name: '', error: remoteTerminalText(why) }
      return { name: res?.name || '', error: res?.error || '' }
    },
    write: (sessionId, name, data) =>
      wrap(AgentService.RemoteWriteTerminal(hostId, sessionId, name, data)),
    resize: (sessionId, name, cols, rows) =>
      wrap(AgentService.RemoteResizeTerminal(hostId, sessionId, name, cols, rows)),
    dismiss: (sessionId, name) => wrap(AgentService.RemoteDismissTerminal(hostId, sessionId, name)),
    privacy: (sessionId, name, enabled) =>
      wrap(AgentService.RemoteSetTerminalPrivacy(hostId, sessionId, name, enabled)),
    mouse: (sessionId, name, action, button, mods, col, row, cellW, cellH) =>
      wrap(AgentService.RemoteSendTerminalMouse(hostId, sessionId, name, action, button, mods, col, row, cellW, cellH)),
    // URLs open in THIS machine's browser — it is the reader's screen, wherever the terminal is.
    openURL: async (url) => {
      await AgentService.OpenURL(url)
    },
    subscribe: (onTerminal, onRefresh) => {
      const off = Events.On('remote:event', (event) => {
        const ev = event?.data as Record<string, any> | null
        if (!ev || ev.hostId !== hostId) return
        if (ev.type === 'terminal_updated') {
          onTerminal(String(ev.sessionId || ''), String(ev.name || ''))
          return
        }
        if (ev.type === 'reconnected' || ev.type === 'lagged') {
          onRefresh(String(ev.sessionId || ''))
        }
      })
      return () => off?.()
    },
  }
}
