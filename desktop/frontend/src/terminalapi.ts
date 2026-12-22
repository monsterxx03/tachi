// Terminal panel data sources.
//
// The right-side terminal panel is one component; where its data comes from is this one
// difference. The local backend talks to this window's own AgentService (the PC the panel has
// always talked to); the remote backend talks to another machine's terminal endpoints through
// desktop/remote_client.go and desktop/remote_ws.go. Both render with the same types
// (TerminalEntryVO / TerminalFrameVO), so the panel needs no second set of shapes.
//
// Live screens are push-driven: the panel calls `watch(sessionId, name)` when viewing a
// terminal and receives incremental row diffs over `onFrame` (plain text is fetched on demand
// via `plain()` only for Copy / Send-to-AI).

import { Events } from '@wailsio/runtime'
import {
  AgentService,
  type StartShellResultVO,
  type TerminalEntryVO,
  type TerminalFrameVO,
} from '../bindings/github.com/monsterxx03/tachi/desktop'
import type { OpenFile } from './useFileTree'

export interface TerminalEventHandlers {
  onFrame: (frame: TerminalFrameVO) => void
  onClosed: (sessionId: string, name: string) => void
  onListChanged: (sessionId: string, name: string) => void
  onRefresh: (sessionId: string) => void
}

export type TerminalBackend = {
  list(sessionId: string): Promise<TerminalEntryVO[]>
  /**
   * Subscribe to live screen frames for (sessionId, name). Local returns the
   * initial full frame directly; remote sends WS `term_watch` and receives the
   * initial full frame asynchronously via `onFrame`.
   */
  watch(sessionId: string, name: string): Promise<TerminalFrameVO | null>
  /** Stop watching any terminal so the backend skips rendering when panel is hidden. */
  unwatch(): void
  /** Fetch clean unwrapped plain text on demand (for Copy / Send-to-AI). */
  plain(sessionId: string, name: string): Promise<string>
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
  /** Terminal frame pushes, close notices, and list-change notifications. */
  subscribe(handlers: TerminalEventHandlers): () => void
}

export const localTerminalBackend: TerminalBackend = {
  list: (sessionId) => AgentService.ListSessionTerminals(sessionId).then((list) => list || []),
  watch: (sessionId, name) => AgentService.WatchSessionTerminal(sessionId, name).then((frame) => frame ?? null),
  unwatch: () => {
    void AgentService.WatchSessionTerminal('', '').catch(() => {})
  },
  plain: (sessionId, name) => AgentService.GetTerminalPlain(sessionId, name).then((p) => p || ''),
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
  subscribe: (handlers) => {
    const offFrame = Events.On('agent:terminal_frame', (event) => {
      const f = event.data as TerminalFrameVO | null
      if (f && f.name) handlers.onFrame(f)
    })
    const offClosed = Events.On('agent:terminal_closed', (event) => {
      const d = event.data as { sessionId?: string; name?: string } | null
      handlers.onClosed(d?.sessionId || '', d?.name || '')
    })
    const offList = Events.On('agent:terminals_changed', (event) => {
      const d = event.data as { sessionId?: string; name?: string } | null
      handlers.onListChanged(d?.sessionId || '', d?.name || '')
    })
    const offTasks = Events.On('agent:tasks_changed', (event) => {
      const d = event.data as { sessionId?: string } | null
      handlers.onRefresh(d?.sessionId || '')
    })
    return () => {
      offFrame?.()
      offClosed?.()
      offList?.()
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
    watch: async (sessionId, name) => {
      await AgentService.RemoteWatchTerminal(hostId, sessionId, name).catch(() => '')
      // Remote host immediately pushes a full term_frame over the WebSocket.
      return null
    },
    unwatch: () => {
      void AgentService.RemoteWatchTerminal(hostId, '', '').catch(() => {})
    },
    plain: async (sessionId, name) => {
      const [plain, why] = await AgentService.RemoteTerminalPlain(hostId, sessionId, name).catch(
        () => ['', '连不上这台机器'] as [string, string],
      )
      if (why) return ''
      return plain || ''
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
    subscribe: (handlers) => {
      const off = Events.On('remote:event', (event) => {
        const ev = event?.data as Record<string, any> | null
        if (!ev || ev.hostId !== hostId) return
        if (ev.type === 'term_frame' && ev.frame) {
          handlers.onFrame(ev.frame as TerminalFrameVO)
          return
        }
        if (ev.type === 'term_closed') {
          handlers.onClosed(String(ev.sessionId || ''), String(ev.name || ''))
          return
        }
        if (ev.type === 'terminals_changed') {
          handlers.onListChanged(String(ev.sessionId || ''), String(ev.name || ''))
          return
        }
        if (ev.type === 'reconnected' || ev.type === 'lagged') {
          handlers.onRefresh(String(ev.sessionId || ''))
        }
      })
      return () => off?.()
    },
  }
}
